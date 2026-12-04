# Messaging adapters

Put each push-channel integration in its own package here. The [Telegram adapter](telegram/) is a working example.

## Register the adapter

Implement [`transport.Adapter`](../transport/adapter.go) on the platform client.

| Method | Responsibility |
| --- | --- |
| `ChannelID()` | Return the stable, unique identifier used to route notifications. |
| `Start(transport.Ingress)` | Store the ingress and start receiving platform messages and interactions. |
| `Stop()` | Stop receiving updates and release the adapter's platform connections. |
| `SendNotification(ctx, destination, text)` | Deliver reminders and background review notices to the destination's chat and topic. Return delivery errors to the caller. |

Export an `Open(transport.Runtime) (transport.Adapter, error)` factory. Return `nil, nil` when the integration is disabled. Pass the factory to `server.New` from the startup wiring in [`serve.go`](../cli/serve.go).

```go
var _ transport.Adapter = (*Bot)(nil)
var _ transport.Presenter = (*conversation)(nil)
```

These declarations make a missing or mismatched method a compile error.

## Connect inbound messages and commands

Authorize the platform sender as a Lili user before accepting a message or button interaction. Interactive turns can read this installation's shared chat history and manage its schedules. Scope the stable session ID to the channel and conversation. Set `Incoming.Destination` to the registered channel ID and source chat and topic. Keep those IDs consistent across messages, approvals and notifications. Grant `CanManageSafety` only to authorized operators.

A reply in a shared chat or topic is visible to that conversation's participants. Sender authorization controls who can ask Lili to retrieve information.

Pass `ingress.Submit(incoming, presenter)` a fresh presenter for the incoming conversation. Expose `transport.CommandMenu()` in the platform's command picker. Convert a native command and its text option to the same slash text a user could type, such as `/ask Summarize this`. The gateway parses aliases, executes commands, and manages turn ordering and interruption. For native approve and reject buttons, pass the verified conversation and approval ID to `ingress.Decide`.

Set `Incoming.Files` to callbacks that download the attachment with the supplied context and save it through `attachments.Save`. The adapter owns the platform's download API and size limits. The gateway handles batch cleanup and prepares attachments for the model.

## Present outbound events

Implement [`transport.Presenter`](../transport/gateway.go) for one inbound conversation. It can hold platform message or interaction IDs for updates during a turn.

| Method | Responsibility |
| --- | --- |
| `Typing` | Start the typing indicator and return a function that stops it. |
| `Progress` | Display live tool and retry state using the supplied event. |
| `Approval` | Show the pending approval with controls bound to its request ID. |
| `Decision` | Acknowledge the operator's decision before the gateway resumes the work. |
| `Whiteboard` | Display or upload the whiteboard result. |
| `Reply` | Deliver command replies, status messages, and errors. |
| `Answer` | Deliver the final assistant response. |
| `File` | Upload from the verified file handle before the method returns. |
| `Close` | Clear temporary indicators at the end of the turn, including on interruption. |

Exercise allowed and denied senders, messages and attachments, a new message interrupting the previous turn, approval in the source conversation, and notification delivery to the original topic. The [transport tests](../transport/) cover the gateway and notification contracts with a fake integration.
