package main

import (
	"encoding/json"
	"time"
)

// envelope is the part of signal-cli's message envelope the plugin reads.
type envelope struct {
	SourceNumber string `json:"sourceNumber"`
	Source       string `json:"source"`
	SourceUUID   string `json:"sourceUuid"`
	SourceName   string `json:"sourceName"`
	Timestamp    int64  `json:"timestamp"`

	DataMessage *dataMessage `json:"dataMessage"`
	EditMessage *struct {
		TargetSentTimestamp int64        `json:"targetSentTimestamp"`
		DataMessage         *dataMessage `json:"dataMessage"`
	} `json:"editMessage"`
	SyncMessage *struct {
		SentMessage *sentMessage `json:"sentMessage"`
	} `json:"syncMessage"`
}

type dataMessage struct {
	Timestamp   int64             `json:"timestamp"`
	Message     string            `json:"message"`
	Attachments []json.RawMessage `json:"attachments"`
	GroupInfo   *struct {
		GroupID string `json:"groupId"`
	} `json:"groupInfo"`
}

// sentMessage is a message the owner sent from another device (the phone).
type sentMessage struct {
	dataMessage
	Destination       string `json:"destination"`
	DestinationNumber string `json:"destinationNumber"`
	DestinationUUID   string `json:"destinationUuid"`
}

func (e *envelope) number() string {
	if e.SourceNumber != "" {
		return e.SourceNumber
	}
	return e.Source
}

// text is what to cache for a data message, or "" to skip it (reactions,
// receipts, typing, group messages and the like).
func (d *dataMessage) text() string {
	if d == nil || d.GroupInfo != nil {
		return ""
	}
	if d.Message != "" {
		return d.Message
	}
	if len(d.Attachments) > 0 {
		return "[an attachment, which Footman does not read]"
	}
	return ""
}

func millis(ms int64) time.Time {
	if ms <= 0 {
		return time.Now()
	}
	return time.UnixMilli(ms)
}

// ingest caches one "receive" notification. It returns who the message was
// from when it was an incoming one that should be announced.
func (s *store) ingest(params json.RawMessage) (from who, incoming bool) {
	var p struct {
		Envelope *envelope `json:"envelope"`
		Result   *struct {
			Envelope *envelope `json:"envelope"`
		} `json:"result"`
	}
	if json.Unmarshal(params, &p) != nil {
		return who{}, false
	}
	env := p.Envelope
	if env == nil && p.Result != nil {
		env = p.Result.Envelope
	}
	if env == nil {
		return who{}, false
	}

	switch {
	case env.EditMessage != nil && env.EditMessage.DataMessage != nil:
		d := env.EditMessage.DataMessage
		if t := d.text(); t != "" {
			if pe := s.add(env.number(), env.SourceUUID, env.SourceName,
				message{Text: t, At: millis(d.Timestamp)}, true, millis(env.EditMessage.TargetSentTimestamp)); pe != nil {
				return pe.who(), false // an edit is not announced again
			}
		}
	case env.DataMessage != nil:
		d := env.DataMessage
		t := d.text()
		if t == "" {
			return who{}, false
		}
		at := millis(d.Timestamp)
		if d.Timestamp <= 0 {
			at = millis(env.Timestamp)
		}
		if pe := s.add(env.number(), env.SourceUUID, env.SourceName, message{Text: t, At: at}, true, time.Time{}); pe != nil {
			return pe.who(), true
		}
	case env.SyncMessage != nil && env.SyncMessage.SentMessage != nil:
		sm := env.SyncMessage.SentMessage
		t := sm.dataMessage.text()
		num := sm.DestinationNumber
		if num == "" {
			num = sm.Destination
		}
		if t != "" {
			s.add(num, sm.DestinationUUID, "", message{Out: true, Text: t, At: millis(sm.Timestamp)}, false, time.Time{})
		}
	}
	return who{}, false
}
