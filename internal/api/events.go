package api

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/platform"
)

// EventMethod is the notification method events are pushed with.
const EventMethod = "event"

// Event is the params of an "event" notification.
type Event struct {
	// Subscription is the ID events.subscribe returned.
	Subscription string `json:"subscription"`
	// Topic is the bus topic, such as "pipeline.state".
	Topic string `json:"topic"`
	// Seq numbers events across the daemon in publish order. A gap means the
	// client missed events, because it fell behind or is not subscribed to
	// the topics in between.
	Seq uint64 `json:"seq"`
	// At is when the event was published.
	At time.Time `json:"at"`
	// Data is the topic's payload (see docs/api/v1.md).
	Data json.RawMessage `json:"data"`
}

// Payloads of the core topics, as the API shows them. They are separate from
// the core types so the public API keeps its snake_case names and string
// enums however the core changes.
type (
	stateData struct {
		From string `json:"from"`
		To   string `json:"to"`
		Turn uint64 `json:"turn"`
	}
	transcriptData struct {
		Turn    uint64 `json:"turn"`
		Trigger string `json:"trigger"`
		Text    string `json:"text"`
		// AudioMS and STTMS are the speech's length and how long
		// speech-to-text took; absent for text that was not spoken.
		AudioMS float64 `json:"audio_ms,omitempty"`
		STTMS   float64 `json:"stt_ms,omitempty"`
	}
	routeData struct {
		Turn  uint64 `json:"turn"`
		Route string `json:"route"`
		Text  string `json:"text"`
	}
	insertedData struct {
		Turn   uint64 `json:"turn"`
		Text   string `json:"text"`
		Method string `json:"method"`
		// LatencyMS is from the push-to-talk key coming up to the insertion
		// finishing; absent when unknown.
		LatencyMS float64 `json:"latency_ms,omitempty"`
		// InsertMS is how long typing or pasting took.
		InsertMS float64 `json:"insert_ms,omitempty"`
	}
	fastPathData struct {
		Turn         uint64 `json:"turn"`
		Rule         string `json:"rule"`
		Error        string `json:"error,omitempty"`
		Reply        string `json:"reply,omitempty"`
		Confirmation string `json:"confirmation,omitempty"`
	}
	toolData struct {
		Turn         uint64          `json:"turn"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args,omitempty"`
		Result       string          `json:"result"`
		IsError      bool            `json:"is_error"`
		Confirmation string          `json:"confirmation,omitempty"`
	}
	settingData struct {
		Key    string `json:"key"`
		Old    string `json:"old"`
		New    string `json:"new"`
		Actor  string `json:"actor"`
		How    string `json:"how"`
		Reason string `json:"reason"`
	}
	replyData struct {
		Turn uint64 `json:"turn"`
		Text string `json:"text"`
	}
	stopData struct {
		Source string   `json:"source"`
		Jobs   []string `json:"jobs"`
		Turns  int      `json:"turns"`
	}
	failureData struct {
		Turn  uint64 `json:"turn"`
		State string `json:"state"`
		Error string `json:"error"`
	}
	wakeData struct {
		Keyword string  `json:"keyword"`
		AtMS    float64 `json:"at_ms"`
	}
	wakeRejectedData struct {
		Turn    uint64  `json:"turn"`
		Reason  string  `json:"reason"`
		AudioMS float64 `json:"audio_ms"`
		STTMS   float64 `json:"stt_ms"`
	}
	outcomeData struct {
		Turn    uint64 `json:"turn"`
		Trigger string `json:"trigger"`
		Route   string `json:"route"`
		Handler string `json:"handler,omitempty"`
		Error   string `json:"error,omitempty"`
	}
	timingData struct {
		Turn         uint64  `json:"turn"`
		Trigger      string  `json:"trigger"`
		WakeToEndMS  float64 `json:"wake_to_end_ms,omitempty"`
		STTMS        float64 `json:"stt_ms"`
		AckMS        float64 `json:"ack_ms,omitempty"`
		FirstTokenMS float64 `json:"first_token_ms,omitempty"`
		FirstAudioMS float64 `json:"first_audio_ms,omitempty"`
	}
	acknowledgedData struct {
		Turn      uint64  `json:"turn"`
		LatencyMS float64 `json:"latency_ms,omitempty"`
		LeadMS    float64 `json:"lead_ms"`
		ClipMS    float64 `json:"clip_ms"`
	}
	speechData struct {
		Turn    uint64  `json:"turn"`
		AfterMS float64 `json:"after_ms"`
	}
	micData struct {
		Mic string `json:"mic"`
	}
	speakerData struct {
		Turn    uint64  `json:"turn"`
		Speaker string  `json:"speaker"`
		Score   float64 `json:"score"`
		AudioMS float64 `json:"audio_ms"`
		Action  string  `json:"action"`
		Answer  bool    `json:"answer,omitempty"`
		Error   string  `json:"error,omitempty"`
	}
	guestData struct {
		Allowed bool       `json:"allowed"`
		Until   *time.Time `json:"until,omitempty"`
		Ended   int        `json:"ended,omitempty"`
		How     string     `json:"how"`
	}
	dictationData struct {
		Active  bool   `json:"active"`
		Phase   string `json:"phase,omitempty"`
		Message string `json:"message"`
		Target  string `json:"target,omitempty"`
		Reason  string `json:"reason,omitempty"`
	}
	coachingData struct {
		Turn         uint64         `json:"turn"`
		Words        *int           `json:"words,omitempty"`
		SpeakingMS   float64        `json:"speaking_ms,omitempty"`
		Fillers      int            `json:"fillers,omitempty"`
		FillerCounts map[string]int `json:"filler_counts,omitempty"`
		Corrections  int            `json:"corrections,omitempty"`
		LongPauses   int            `json:"long_pauses,omitempty"`
		PausesKnown  bool           `json:"pauses_known,omitempty"`
		Sentences    int            `json:"sentences,omitempty"`
		Exercise     bool           `json:"exercise,omitempty"`
		Correction   string         `json:"correction,omitempty"`
	}
	jobData struct {
		ID      string    `json:"id"`
		Prompt  string    `json:"prompt"`
		Status  string    `json:"status"`
		Message string    `json:"message"`
		At      time.Time `json:"at"`
		Diff    string    `json:"diff,omitempty"`
	}
)

// micName is the API name of a tray (microphone) status.
func micName(s platform.TrayStatus) string {
	switch s {
	case platform.MicOff:
		return "off"
	case platform.WakeListening:
		return "wake_listening"
	case platform.Recording:
		return "recording"
	}
	return "unknown"
}

// eventData converts a bus payload to its API shape. Payloads without an API
// shape of their own are sent as encoding/json renders them.
func eventData(data any) any {
	switch d := data.(type) {
	case core.StateChange:
		return stateData{From: d.From.String(), To: d.To.String(), Turn: d.Turn}
	case core.Transcript:
		return transcriptData{Turn: d.Turn, Trigger: d.Trigger.String(), Text: d.Text, AudioMS: ms(d.Audio), STTMS: ms(d.Took)}
	case core.Routed:
		return routeData{Turn: d.Turn, Route: d.Route.Kind.String(), Text: d.Route.Text}
	case core.Insertion:
		return insertedData{Turn: d.Turn, Text: d.Text, Method: string(d.Method), LatencyMS: ms(d.Latency), InsertMS: ms(d.Took)}
	case core.FastPathRan:
		return fastPathData{Turn: d.Turn, Rule: d.Rule, Error: d.Err, Reply: d.Reply, Confirmation: d.Confirmation}
	case core.ToolRan:
		return toolData{Turn: d.Turn, Name: d.Name, Args: d.Args, Result: d.Result, IsError: d.IsError, Confirmation: d.Confirmation}
	case core.SettingChange:
		return settingData(d)
	case core.Reply:
		return replyData(d)
	case core.Stopped:
		jobs := d.Jobs
		if jobs == nil {
			jobs = []string{}
		}
		return stopData{Source: string(d.Source), Jobs: jobs, Turns: d.Turns}
	case core.Failure:
		return failureData{Turn: d.Turn, State: d.State.String(), Error: d.Err}
	case core.Wake:
		return wakeData{Keyword: d.Keyword, AtMS: ms(d.At)}
	case core.WakeRejection:
		return wakeRejectedData{Turn: d.Turn, Reason: d.Reason, AudioMS: ms(d.Audio), STTMS: ms(d.Took)}
	case core.Outcome:
		return outcomeData{Turn: d.Turn, Trigger: d.Trigger.String(), Route: d.Route.String(), Handler: d.Handler, Error: d.Err}
	case core.TurnTiming:
		return timingData{Turn: d.Turn, Trigger: d.Trigger.String(), WakeToEndMS: ms(d.WakeToEnd), STTMS: ms(d.Transcribe),
			AckMS: ms(d.Ack), FirstTokenMS: ms(d.FirstToken), FirstAudioMS: ms(d.FirstAudio)}
	case core.Acknowledgement:
		return acknowledgedData{Turn: d.Turn, LatencyMS: ms(d.Latency), LeadMS: ms(d.Lead), ClipMS: ms(d.Clip)}
	case core.SpeechStart:
		return speechData{Turn: d.Turn, AfterMS: ms(d.After)}
	case platform.TrayStatus:
		return micData{Mic: micName(d)}
	case core.SpeakerCheck:
		return speakerData{Turn: d.Turn, Speaker: d.Speaker, Score: math.Round(d.Score*1000) / 1000, AudioMS: ms(d.Audio), Action: d.Action, Answer: d.Answer, Error: d.Err}
	case core.GuestChange:
		g := guestData{Allowed: d.Allowed, Ended: d.Ended, How: d.How}
		if d.Allowed {
			g.Until = &d.Until
		}
		return g
	case core.DictationStatus:
		return dictationData(d)
	case core.CoachingSample:
		c := coachingData{Turn: d.Turn, Exercise: d.Exercise, Correction: d.Correction}
		if st := d.Stats; st != nil {
			c.Words, c.SpeakingMS, c.Fillers, c.FillerCounts = &st.Words, ms(st.Speaking), st.Fillers, st.FillerCounts
			c.Corrections, c.LongPauses, c.PausesKnown, c.Sentences = st.Corrections, st.LongPauses, st.PausesKnown, st.Sentences
		}
		return c
	case core.JobEvent:
		return jobData{ID: d.ID, Prompt: d.Prompt, Status: d.Update.Status.String(), Message: d.Update.Message, At: d.Update.At, Diff: d.Update.Diff}
	}
	return data
}

// topicFilter matches topics against a subscription's patterns: an exact
// name ("pipeline.state"), a prefix ending in ".*" ("pipeline.*"), or "*".
// No patterns means every topic.
type topicFilter []string

func (f topicFilter) match(topic string) bool {
	if len(f) == 0 {
		return true
	}
	for _, p := range f {
		if p == "*" || p == topic {
			return true
		}
		if prefix, ok := strings.CutSuffix(p, "*"); ok && strings.HasSuffix(prefix, ".") && strings.HasPrefix(topic, prefix) {
			return true
		}
	}
	return false
}

// toEvent converts a bus event for subscription id.
func toEvent(id string, ev bus.Event[any]) (Event, error) {
	b, err := json.Marshal(eventData(ev.Data))
	if err != nil {
		return Event{}, err
	}
	return Event{Subscription: id, Topic: ev.Topic, Seq: ev.Seq, At: ev.At, Data: b}, nil
}
