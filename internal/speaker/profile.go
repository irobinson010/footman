package speaker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// ProfileVersion is the profile file's format version.
const ProfileVersion = 1

// Profile is the owner's voice as stored: the averaged embedding of the
// enrollment readings and how many there were, never audio (ADR-0077).
type Profile struct {
	Version int `json:"version"`
	// Model is the catalog ID of the model that made the embeddings; a
	// profile is only used with the same model.
	Model string `json:"model"`
	// Dim is the embedding length.
	Dim int `json:"dim"`
	// Count is how many readings were averaged.
	Count int `json:"count"`
	// Enrolled is when the owner enrolled.
	Enrolled time.Time `json:"enrolled"`
	// Centroid is the normalized average of the readings' embeddings.
	Centroid []float32 `json:"centroid"`
	// Adapted is the running average of confident owner utterances, and
	// AdaptCount how many went into it (speaker.adapt).
	Adapted    []float32 `json:"adapted,omitempty"`
	AdaptCount int       `json:"adapt_count,omitempty"`
}

// ProfilePath is where the owner's profile lives under the data folder.
func ProfilePath(dataDir string) string { return filepath.Join(dataDir, "voice", "owner.json") }

// current is the vector a voice is scored against: the enrolled centroid,
// blended with the adaptation vector, which never weighs more than
// AdaptMaxWeight.
func (p *Profile) current() []float32 {
	if p.AdaptCount == 0 || len(p.Adapted) != len(p.Centroid) {
		return p.Centroid
	}
	w := AdaptMaxWeight * min(1, float64(p.AdaptCount)/AdaptRamp)
	if v := blend(p.Centroid, 1-w, p.Adapted, w); v != nil {
		return v
	}
	return p.Centroid
}

// adapt folds emb into the adaptation vector.
func (p *Profile) adapt(emb []float32) {
	e := normalized(emb)
	if e == nil || len(e) != len(p.Centroid) {
		return
	}
	if p.AdaptCount == 0 || len(p.Adapted) != len(e) {
		p.Adapted = e
	} else if v := blend(p.Adapted, 1-AdaptRate, e, AdaptRate); v != nil {
		p.Adapted = v
	}
	p.AdaptCount++
}

func (p *Profile) valid() error {
	switch {
	case p.Version != ProfileVersion:
		return fmt.Errorf("unknown profile version %d", p.Version)
	case p.Dim <= 0 || len(p.Centroid) != p.Dim:
		return errors.New("the profile's embedding has the wrong length")
	case normalized(p.Centroid) == nil:
		return errors.New("the profile's embedding is empty")
	case len(p.Adapted) != 0 && len(p.Adapted) != p.Dim:
		return errors.New("the profile's adaptation has the wrong length")
	}
	return nil
}

// LoadProfile reads the profile at path. A missing file is (nil, nil).
func LoadProfile(path string) (*Profile, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p Profile
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("voice profile %s: %w", path, err)
	}
	if err := p.valid(); err != nil {
		return nil, fmt.Errorf("voice profile %s: %w", path, err)
	}
	return &p, nil
}

// SaveProfile writes p to path (mode 0600, its folder 0700), replacing what
// was there in one step.
func SaveProfile(path string, p *Profile) error {
	if err := p.valid(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".owner-*.json")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// RemoveProfile deletes the profile at path and reports whether there was
// one.
func RemoveProfile(path string) (bool, error) {
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
