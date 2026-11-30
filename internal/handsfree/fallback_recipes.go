package handsfree

import (
	"bytes"
	_ "embed" // the built-in recipe file
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// App recipes (ADR-0046 section 7 rung 1, ADR-0069): per-app key sequences
// that use the app's own Find and Replace, for apps whose text Footman cannot
// read. They are data (recipes/recipes.json, plus an optional file of the
// owner's), so an app is added without a release.

//go:embed recipes/recipes.json
var builtinRecipes []byte

// RecipeStep is one thing a recipe does: press a chord, or type text. Text may
// hold {find} and {replace}, which stand for the spoken phrases.
type RecipeStep struct {
	Key  string `json:"key,omitempty"`
	Type string `json:"type,omitempty"`
}

// AppRecipe is what is known about one app.
type AppRecipe struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Match lists application identifiers (the window's app id or class,
	// any case, a ".desktop" suffix ignored) that are this app. A name
	// matches when it equals an entry or its last dot-separated part does.
	Match []string `json:"match"`
	// PlainText marks an app whose text is plain, so the clipboard round
	// trip loses nothing (and is still off until the owner allows the app).
	PlainText  bool         `json:"plain_text"`
	Find       []RecipeStep `json:"find,omitempty"`
	Replace    []RecipeStep `json:"replace,omitempty"`
	ReplaceAll []RecipeStep `json:"replace_all,omitempty"`
}

// Recipes is a set of app recipes.
type Recipes struct {
	apps []AppRecipe
}

type recipeFile struct {
	Version int         `json:"version"`
	Apps    []AppRecipe `json:"apps"`
}

// ParseRecipes reads a recipe file and checks it: every step is one key or one
// text, every key is a single valid chord that the deny list allows, every
// text uses only the two placeholders, and an operation that needs a phrase
// has a step that types it.
func ParseRecipes(data []byte, deny DenyList) (*Recipes, error) {
	var f recipeFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var raw struct {
		recipeFile
		Comment string `json:"comment"`
	}
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("recipes: %w", err)
	}
	f = raw.recipeFile
	if f.Version != 1 {
		return nil, fmt.Errorf("recipes: version %d is not supported", f.Version)
	}
	seen := map[string]bool{}
	for i := range f.Apps {
		a := &f.Apps[i]
		a.ID = strings.ToLower(strings.TrimSpace(a.ID))
		if a.ID == "" || len(a.Match) == 0 {
			return nil, fmt.Errorf("recipes: app %d needs an id and match", i+1)
		}
		if seen[a.ID] {
			return nil, fmt.Errorf("recipes: %s is listed twice", a.ID)
		}
		seen[a.ID] = true
		for op, steps := range map[string]struct {
			s       []RecipeStep
			replace bool
		}{"find": {a.Find, false}, "replace": {a.Replace, true}, "replace_all": {a.ReplaceAll, true}} {
			if err := checkSteps(steps.s, steps.replace, deny); err != nil {
				return nil, fmt.Errorf("recipes: %s %s: %w", a.ID, op, err)
			}
		}
	}
	return &Recipes{apps: f.Apps}, nil
}

func checkSteps(steps []RecipeStep, replace bool, deny DenyList) error {
	if len(steps) == 0 {
		return nil
	}
	if len(steps) > 2*MaxSteps {
		return fmt.Errorf("more than %d steps", 2*MaxSteps)
	}
	var find, repl bool
	for i, st := range steps {
		if (st.Key == "") == (st.Type == "") {
			return fmt.Errorf("step %d needs exactly one of key and type", i+1)
		}
		if st.Key != "" {
			seq, err := Parse(st.Key)
			if err != nil || seq.Presses() != 1 {
				return fmt.Errorf("step %d: %q is not one chord", i+1, st.Key)
			}
			if combo, denied := deny.FirstDenied(seq); denied {
				return fmt.Errorf("step %d: %s is on the deny list", i+1, combo)
			}
			continue
		}
		rest := strings.ReplaceAll(strings.ReplaceAll(st.Type, "{find}", ""), "{replace}", "")
		if strings.ContainsAny(rest, "{}") {
			return fmt.Errorf("step %d: only {find} and {replace} may be used", i+1)
		}
		if strings.Contains(rest, "\n") || strings.Contains(rest, "\r") {
			return fmt.Errorf("step %d: text may not hold a line break", i+1)
		}
		find = find || strings.Contains(st.Type, "{find}")
		repl = repl || strings.Contains(st.Type, "{replace}")
	}
	if !find || (replace && !repl) {
		return fmt.Errorf("it never types the phrase")
	}
	return nil
}

// DefaultRecipes returns the built-in recipes.
func DefaultRecipes() *Recipes {
	r, err := ParseRecipes(builtinRecipes, NewDenyList(DefaultDeny))
	if err != nil {
		panic("handsfree: built-in recipes: " + err.Error()) // a test keeps this from shipping
	}
	return r
}

// LoadRecipes reads the owner's recipe file and lays it over base: an app with
// the same id replaces the built-in one, any other is added. An empty path
// returns base.
func LoadRecipes(path string, base *Recipes, deny DenyList) (*Recipes, error) {
	if path == "" {
		return base, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return base, fmt.Errorf("recipes: %w", err)
	}
	extra, err := ParseRecipes(data, deny)
	if err != nil {
		return base, err
	}
	return base.merged(extra), nil
}

func (r *Recipes) merged(extra *Recipes) *Recipes {
	out := &Recipes{}
	if r != nil {
		out.apps = append(out.apps, r.apps...)
	}
	for _, a := range extra.apps {
		replaced := false
		for i := range out.apps {
			if out.apps[i].ID == a.ID {
				out.apps[i], replaced = a, true
			}
		}
		if !replaced {
			out.apps = append(out.apps, a)
		}
	}
	return out
}

// For returns the recipe of app (a window's application identifier), if there
// is one. An empty app has none.
func (r *Recipes) For(app string) (AppRecipe, bool) {
	if r == nil {
		return AppRecipe{}, false
	}
	for _, a := range r.apps {
		for _, m := range a.Match {
			if appMatches(app, m) {
				return a, true
			}
		}
	}
	return AppRecipe{}, false
}

// appMatches reports whether the application identifier app is the one named
// by entry: equal, any case and ignoring ".desktop", or equal to the last
// dot-separated part ("org.kde.kate" is "kate"). It never matches by
// substring, so "code" is not "barcode".
func appMatches(app, entry string) bool {
	clean := func(s string) string {
		return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".desktop")
	}
	app, entry = clean(app), clean(entry)
	if app == "" || entry == "" {
		return false
	}
	return app == entry || app[strings.LastIndex(app, ".")+1:] == entry
}

// Apps returns the recipes, for tests and `footman` listings.
func (r *Recipes) Apps() []AppRecipe {
	if r == nil {
		return nil
	}
	return append([]AppRecipe(nil), r.apps...)
}

// expand fills the placeholders of a step's text.
func (s RecipeStep) expand(find, repl string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s.Type, "{find}", find), "{replace}", repl)
}
