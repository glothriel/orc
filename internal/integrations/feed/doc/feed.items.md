The feed is fetched on every node run; orc keeps no history of items. `since` is inclusive, so the `published` of a `feed.item` event brings its own item back.

## Pitfalls

- Items without a time are returned only when `since` is empty.
- Only the newest `limit` items are returned; narrow with `since` when `truncated` is true.
- It does not accept `workspace`.

## Example

```yaml
version: 1
name: feed-items-example
nodes:
  read:
    type: feed.items
    feed: releases
    since: "2024-01-01T00:00:00Z"
    limit: 10
    on: { done: done, failed: done }
  done: { type: end }
```
