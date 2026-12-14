The `subject` is `github:<repo>#<number>`. The actor is the reviewer (a bot if orc wrote the review: a review whose comments all carry an orc marker, and whose body is empty or carries one, is a bot's with a bot token and with a human token).

`comments` may hold replies as well as root comments: a single inline comment and a reply in an existing thread are each a one-comment `COMMENTED` review. `in_reply_to_id` is the id of the thread root and 0 for a root comment, so a workflow that wants only the root comments filters with `in_reply_to_id == 0`.
