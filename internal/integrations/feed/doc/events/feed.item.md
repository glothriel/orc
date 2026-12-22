The plugin polls every feed of `plugins.feed.feeds` every `poll_interval` (default 60s) and fires once for each item whose id was not in the previous poll. The `subject` is `feed:<name>`; there is no actor. A `wait`, an `interrupt` or a `trigger` can take it.

The first poll of a feed is a baseline and fires nothing; snapshots are stored, so a restart replays nothing. An item that disappears from the feed and returns does not fire again: the event's dedupe key is `feed:<name>:<id>`.

The event carries no content or summary; read them with the node `feed.items`. An item without a time takes the time of the poll that first saw it as `published`.

A failed poll (status 400 or more, a timeout, a body over 8 MiB, a body that is not a feed) is logged and retried at the next poll; the last good snapshot stays, and the other feeds are not stopped.
