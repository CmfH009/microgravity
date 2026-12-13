# Microgravity

Microgravity is a local-first AI coding assistant that routes prompts across local inference engines and cloud providers through an interactive terminal studio.

## Language

### Routing & Inference

**Routing Mode**:
The strategy that governs whether a prompt runs locally, in the cloud, or dynamically across both based on complexity and availability.
_Avoid_: Provider mode, execution strategy, backend mode

**Local Discovery**:
The automatic detection of locally running inference servers and the models they currently serve.
_Avoid_: Endpoint scanning, server probing, model detection

**Magnitude**:
The bundled local inference server that Microgravity can start and manage on demand for local model execution.
_Avoid_: Local runtime, bundled server, llama server

### Interactive Studio & Session Lifecycle

**Studio TUI**:
The interactive full-screen terminal interface for composing prompts, inspecting streamed responses, and managing session overlays.
_Avoid_: Terminal UI, console view, TUI shell

**Turn Generation**:
A single prompt-and-response cycle within a conversation, including any tool calls and streamed output produced before the assistant finishes.
_Avoid_: Completion cycle, inference round, chat turn

**Slash Session**:
An interactive command context that interprets slash commands to inspect or mutate active session state, models, and history.
_Avoid_: Command router, slash handler, CLI session

**Checkpoint / Rewind**:
A saved conversation and workspace state snapshot that allows rolling a session back to an earlier **Turn Generation**.
_Avoid_: Undo state, history rollback, restore point

**Caveman Level**:
The configured terseness setting that controls how aggressively assistant responses compress phrasing and omit filler.
_Avoid_: Verbosity level, brevity mode, compression tier
