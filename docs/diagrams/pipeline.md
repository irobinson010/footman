# Pipeline

The state machine from [design §5](../design.md#5-pipeline). A wake word or hotkey starts a turn. Dictation is inserted at the cursor. Commands get a fast path or the AI with tools. A long task is handed to a worker by the `start_task` tool (once a worker exists), and the pipeline returns to idle at once. The state names are the ones `pipeline.state` events carry (`internal/core/events.go`).

*Figure: the break-glass stop ("Alfred, stop everything", wake word required, or the hotkey or tray icon) cancels jobs, stops speech and mutes the mic, and returns the pipeline to idle from any state. It is not a state of its own.*

```mermaid
stateDiagram-v2
    [*] --> idle

    state "Listening" as listening
    state "Transcribing" as transcribing
    state "Routing" as routing
    state "Cleaning" as cleanup
    state "Inserting" as insert
    state "Acknowledging" as ack
    state "Fast path" as fastPath
    state "Thinking" as thinking
    state "Running tool" as runningTool
    state "Replying" as reply
    state "Follow-up listening" as followUp

    idle --> listening: wake word or hotkey
    listening --> transcribing: end of speech
    transcribing --> routing

    routing --> cleanup: dictation
    cleanup --> insert
    insert --> idle

    routing --> ack: command
    ack --> fastPath: simple command
    ack --> thinking: needs AI
    fastPath --> reply
    thinking --> runningTool: tool call
    runningTool --> thinking: tool result
    thinking --> reply: answer, or start_task (long task, the job runs on)
    reply --> idle

    reply --> followUp: a question or a reply to answer
    followUp --> transcribing: speech, no wake word
    followUp --> idle: timeout

    listening --> idle: break-glass stop
    transcribing --> idle: break-glass stop
    routing --> idle: break-glass stop
    thinking --> idle: break-glass stop
    runningTool --> idle: break-glass stop
    reply --> idle: break-glass stop
```
