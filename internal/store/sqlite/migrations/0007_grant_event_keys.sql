-- The grant job event names its keys access and tools (they were egress and
-- capabilities). An event that has the new key already keeps it.
UPDATE job_events
SET data = json_remove(
  CASE
    WHEN json_type(data, '$.Data.access') IS NULL
      THEN json_set(data, '$.Data.access', json(json_extract(data, '$.Data.egress')))
    ELSE data
  END,
  '$.Data.egress')
WHERE json_extract(data, '$.Kind') = 'grant'
  AND json_type(data, '$.Data.egress') IS NOT NULL;

UPDATE job_events
SET data = json_remove(
  CASE
    WHEN json_type(data, '$.Data.tools') IS NULL
      THEN json_set(data, '$.Data.tools', json(json_extract(data, '$.Data.capabilities')))
    ELSE data
  END,
  '$.Data.capabilities')
WHERE json_extract(data, '$.Kind') = 'grant'
  AND json_type(data, '$.Data.capabilities') IS NOT NULL;
