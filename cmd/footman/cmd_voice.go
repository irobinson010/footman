package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/api"
	"github.com/irobinson010/footman/internal/speaker"
)

func init() {
	register(command{name: "voice", summary: "teach Footman your voice, or forget it (`footman voice enroll|forget|status`)", run: cmdVoice})
}

// voiceUsage is the usage line of footman voice.
const voiceUsage = "enroll | forget | status | guests end"

// cmdVoice is `footman voice` (ADR-0077): speaker recognition through the
// daemon, which owns the microphone and the model.
func cmdVoice(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, socket := clientFlags("voice", voiceUsage, stderr)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	sub := strings.Join(fs.Args(), " ")
	switch sub {
	case "enroll", "forget", "status", "guests end":
	default:
		fs.Usage()
		return 2
	}
	c := dial(ctx, *socket, stderr)
	if c == nil {
		return 1
	}
	defer func() { _ = c.Close() }()
	var err error
	switch sub {
	case "enroll":
		err = voiceEnroll(ctx, c, stdout)
	case "forget":
		var res struct {
			Forgotten bool `json:"forgotten"`
		}
		if err = c.Call(ctx, "voice.forget", nil, &res); err == nil {
			if res.Forgotten {
				_, _ = fmt.Fprintln(stdout, "Forgot your voice. Every voice is treated as yours until you enroll again (footman voice enroll).")
			} else {
				_, _ = fmt.Fprintln(stdout, "There was no voice to forget.")
			}
		}
	case "status":
		var st api.VoiceStatus
		if err = c.Call(ctx, "voice.status", nil, &st); err == nil {
			_, _ = fmt.Fprintln(stdout, voiceLine(st))
		}
	case "guests end":
		var res struct {
			Ended int `json:"ended"`
		}
		if err = c.Call(ctx, "voice.guests.end", nil, &res); err == nil {
			_, _ = fmt.Fprintf(stdout, "Ended guest access for %s.\n", plural(res.Ended, "voice"))
		}
	}
	if err != nil {
		return fail(stderr, err)
	}
	return 0
}

// voiceRPC is the part of the API client footman voice uses.
type voiceRPC interface {
	Call(ctx context.Context, method string, params, result any) error
}

// voiceEnroll reads the sentences with the owner, one at a time, until
// enough are kept, then saves the voice. Interrupting it cancels the
// enrollment and leaves any earlier voice as it was.
func voiceEnroll(ctx context.Context, c voiceRPC, out io.Writer) (err error) {
	var start api.EnrollStartResult
	if err := c.Call(ctx, "voice.enroll.start", nil, &start); err != nil {
		return err
	}
	finished := false
	defer func() {
		if !finished {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = c.Call(cctx, "voice.enroll.cancel", api.EnrollParams{Session: start.Session}, nil)
		}
	}()
	_, _ = fmt.Fprintf(out, "Footman will learn your voice from %d short sentences. Read each one aloud when it\n"+
		"appears, in your normal voice, from where you usually speak. Only a summary of your voice\n"+
		"(a list of numbers, never a recording) is kept on this computer. Ctrl-C cancels.\n\n", start.Needed)
	next, shown, misses := 0, -1, 0
	for {
		if next != shown {
			_, _ = fmt.Fprintf(out, "%d/%d  %q\n", next+1, start.Needed, start.Sentences[next])
			shown = next
		}
		var step api.EnrollStep
		if err := c.Call(ctx, "voice.enroll.next", api.EnrollParams{Session: start.Session}, &step); err != nil {
			if ctx.Err() != nil {
				return errors.New("cancelled; your voice was not changed")
			}
			return err
		}
		switch {
		case !step.Heard:
			if misses++; misses >= 3 {
				return errors.New("no speech heard: check the microphone (footman mic check) and try again")
			}
			_, _ = fmt.Fprintln(out, "      I didn't hear anything. Please read it aloud.")
		case !step.Accepted:
			misses = 0
			_, _ = fmt.Fprintf(out, "      %s\n", step.Problem)
		default:
			misses = 0
			_, _ = fmt.Fprintf(out, "      got it (%.1f s)\n", step.Seconds)
		}
		if step.Done {
			break
		}
		next = step.Next
	}
	var res api.EnrollFinishResult
	if err := c.Call(ctx, "voice.enroll.finish", api.EnrollParams{Session: start.Session}, &res); err != nil {
		return err
	}
	finished = true
	_, _ = fmt.Fprintf(out, "\nDone. Footman knows your voice (%s).\n", plural(res.Status.Readings, "reading"))
	switch {
	case res.ModeSet:
		_, _ = fmt.Fprintln(out, "Speaker mode is now \"limit\": a voice Footman does not know can only ask questions.\n"+
			"Change it in the settings page (Permissions, Your voice) or edit speaker.mode in the config file.")
	default:
		_, _ = fmt.Fprintf(out, "Speaker mode stays %q.\n", res.Status.Setting)
	}
	_, _ = fmt.Fprintln(out, "This is not a defense against recordings or voice clones: confirmations by click still apply.")
	return nil
}

// voiceLine describes speaker recognition in one line.
func voiceLine(v api.VoiceStatus) string {
	if !v.Available {
		return "speaker recognition is not available (footman models fetch titanet-small-en)"
	}
	if !v.Enrolled {
		line := "not enrolled (footman voice enroll); every voice is treated as yours"
		switch {
		case v.Mismatch != "":
			line = fmt.Sprintf("the voice profile was made with %s; enroll again (footman voice enroll); until then voices are treated as unknown", v.Mismatch)
		case v.Problem != "":
			line = "the voice profile cannot be used: " + v.Problem + "; until then voices are treated as unknown"
		}
		return line
	}
	line := fmt.Sprintf("enrolled (%s", plural(v.Readings, "reading"))
	if v.Adapted > 0 {
		line += fmt.Sprintf(", adapted from %s", plural(v.Adapted, "command"))
	}
	line += fmt.Sprintf("), mode %s, threshold %.2f", v.Mode, v.Threshold)
	if n := len(v.Guests); n > 0 {
		line += fmt.Sprintf(", %s until %s", plural(n, "guest"), v.Guests[n-1].Local().Format("15:04"))
	}
	if v.Problem != "" {
		line += "; cannot check voices: " + v.Problem + " (they are treated as unknown)"
	}
	if v.Last != "" {
		line += fmt.Sprintf("; last voice %s", v.Last)
		if v.Last != speaker.Unverified && v.Last != speaker.Failed {
			line += fmt.Sprintf(" (score %.2f)", v.LastScore)
		}
	}
	return line
}

// offerVoiceEnroll asks, at the end of setup, whether to teach Footman the
// owner's voice now (ADR-0077). It needs the daemon, which setup has just
// started as a service; without it, it says how to do it later.
func offerVoiceEnroll(ctx context.Context, socket string, in *bufio.Reader, out io.Writer) error {
	yes, err := askYes(micOptions{In: in, Out: out}, "\nTeach Footman your voice now, so other voices can only ask questions? (about a minute)")
	if err != nil || !yes {
		if err == nil {
			_, _ = fmt.Fprintln(out, "You can do it later with: footman voice enroll")
		}
		return err
	}
	var c *api.Client
	for range 10 { // the service may still be starting
		dctx, cancel := context.WithTimeout(ctx, time.Second)
		c, err = api.Dial(dctx, socket)
		cancel()
		if err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if c == nil {
		_, _ = fmt.Fprintln(out, "Footman is not running yet. Once it is, run: footman voice enroll")
		return nil
	}
	defer func() { _ = c.Close() }()
	return voiceEnroll(ctx, c, out)
}
