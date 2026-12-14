Raised inside orc when a human agreed feedback text with the agent of a
[side chat](../../workflows.md#side-chats) and the agent sent it. It is a
**directed** event: it carries the workflow run, only that workflow run's `wait` nodes can
take it, and it starts no workflow run through a `trigger`. The `subject` is
`chat:<chat id>`; the actor is the human who opened the chat. If no
`wait` of the workflow run accepts it when sent, the chat agent gets an error and
nothing is stored.
