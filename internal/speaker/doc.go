// Package speaker is speaker recognition (ADR-0077): it learns the owner's
// voice from a few read sentences, scores each spoken command against it,
// keeps allowed guests in memory for a while, and says what each kind of
// voice may do.
//
// A voice is described by a speaker embedding (speech.SpeakerEmbedder), a
// vector compared by cosine similarity. Only the owner's averaged embedding
// and the number of readings behind it are stored, in a small JSON file;
// audio never is. Guests' embeddings live in memory only. Neither is ever
// logged or published: the pipeline sees an opaque Voice.
//
// It is not authentication. A recording or a clone of the owner's voice
// scores as the owner; the click-to-confirm rules stay the safety boundary.
package speaker
