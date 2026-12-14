The `subject` is `webhook:<endpoint>`. There is no actor, so `author: humans` never matches. Events arrive by HTTP post only, see the [setup](../plugins/webhook.md).

An event nothing takes is dropped, not stored: it is kept only when a waiting workflow run accepts it or a `trigger` or `interrupt` lists the type, and then every body is stored.
