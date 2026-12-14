The `subject` is `github:<repo>#<number>`. The actor is who closed it (`closed_by` of the issue).

The event fires when an issue turns from open to closed between two reads; the first read and a reopen emit nothing. The actor is a bot when it is `bot_login`, a bot account, or when GitHub names no closer, so `author: humans` never matches an orc-made close. A close by a person's token is a human close, even one orc causes (a person merges a pull request saying "closes #N").
