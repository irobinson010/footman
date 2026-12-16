-- Speech coaching (ADR-0086): one row of numbers per measured dictation.
-- Never text or audio. Timestamps are unix milliseconds (UTC).

CREATE TABLE coaching (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    ts            INTEGER NOT NULL,
    words         INTEGER NOT NULL,
    speaking_ms   INTEGER NOT NULL,
    fillers       INTEGER NOT NULL DEFAULT 0,
    filler_counts TEXT    NOT NULL DEFAULT '{}',  -- {"um": 2}: names from coaching.fillers only
    corrections   INTEGER NOT NULL DEFAULT 0,
    long_pauses   INTEGER NOT NULL DEFAULT 0,
    pauses_known  INTEGER NOT NULL DEFAULT 0,
    sentences     INTEGER NOT NULL DEFAULT 0,
    exercise      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX coaching_ts ON coaching(ts);
