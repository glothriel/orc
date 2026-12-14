-- The process that does the work is the worker, not the edge: columns, the index
-- and the Go field keys of stored rows follow. SQLite has no key rename, so each
-- key is set to the old value and the old one removed. Worker ids are values and
-- stay.
ALTER TABLE jobs RENAME COLUMN edge TO worker;
ALTER TABLE affinity RENAME COLUMN edge TO worker;
DROP INDEX jobs_unfinished;
CREATE INDEX jobs_unfinished ON jobs (worker, finished);

UPDATE jobs
SET data = json_remove(json_set(data, '$.Worker', json_extract(data, '$.Edge')), '$.Edge')
WHERE json_type(data, '$.Edge') IS NOT NULL;

UPDATE jobs
SET data = json_remove(json_set(data, '$.Result.Worker', json_extract(data, '$.Result.Edge')), '$.Result.Edge')
WHERE json_type(data, '$.Result.Edge') IS NOT NULL;

UPDATE jobs
SET data = json_remove(json_set(data, '$.Result.Output.worker', json_extract(data, '$.Result.Output.edge')), '$.Result.Output.edge')
WHERE json_type(data, '$.Result.Output.edge') IS NOT NULL;

UPDATE node_runs
SET data = json_remove(json_set(data, '$.Worker', json_extract(data, '$.Edge')), '$.Edge')
WHERE json_type(data, '$.Edge') IS NOT NULL;

UPDATE node_runs
SET data = json_remove(json_set(data, '$.Output.worker', json_extract(data, '$.Output.edge')), '$.Output.edge')
WHERE json_type(data, '$.Output.edge') IS NOT NULL;

UPDATE chats
SET data = json_remove(json_set(data, '$.Worker', json_extract(data, '$.Edge')), '$.Edge')
WHERE json_type(data, '$.Edge') IS NOT NULL;

-- The reserved output field edge of an agent node is worker, in the outputs the
-- state of a workflow run keeps per node.
UPDATE workflow_run_states
SET data = json_set(data, '$.Outputs', json((
  SELECT json_group_object(
    key,
    CASE WHEN json_type(value, '$.edge') IS NOT NULL
      THEN json_remove(json_set(value, '$.worker', json_extract(value, '$.edge')), '$.edge')
      ELSE json(value) END)
  FROM json_each(data, '$.Outputs'))))
WHERE json_type(data, '$.Outputs') = 'object';
