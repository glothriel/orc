The `subject` is `github:<repo>#<number>`. The actor is a bot.

A push to the base branch does not update a pull request, so the poller also reads every open pull request once per pass (one `GET /pulls/{n}` each, which counts against the rate limit) and re-reads those whose mergeable state is `dirty` or `unknown` until resolved; clean ones cause no further reads.
