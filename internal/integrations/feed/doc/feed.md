The plugin reads RSS 2.0 and Atom 1.0 feeds that the operator configures by name. The format is detected, not configured.

```yaml
plugins:
  feed:
    poll_interval: 60s
    feeds:
      releases:
        url: https://example.com/releases.atom
      private:
        url: https://example.com/private.rss
        headers:
          Authorization: env:FEED_TOKEN
```

A name is lowercase letters, digits and `-`. The URL and the header values live only here; a header value is a ref, resolved at each request and never logged. A request times out after 30 seconds; a status of 400 or more, a body over 8 MiB and a body that is not a feed are errors.
