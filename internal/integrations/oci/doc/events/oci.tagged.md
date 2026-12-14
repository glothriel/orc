The plugin polls the tag lists of the repositories in `plugins.oci.registries.<name>.watch` every `poll_interval` (default 60s) and fires once for each tag that is new or whose manifest digest changed. The `subject` is `oci:<registry>/<repository>`; there is no actor. A `wait`, an `interrupt` or a `trigger` can take it.

The first poll of a repository is a baseline and fires nothing; snapshots are stored, so a restart replays nothing. A tag that moves to a new digest fires again with `previous_digest`. A repository the registry does not know yet counts as having no tags, so its first tag fires.

Every poll lists the tags and reads the digest of each tag that matches `tags` with one `HEAD` request, so narrow `tags` with globs (`v*`). A repository with more than 200 matching tags fails its poll with an error that names the `tags` globs; the failure is retried on the next poll and does not stop the other repositories.

`media_type` is the media type of the manifest. It does not tell a Helm chart from an image.
