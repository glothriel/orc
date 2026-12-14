-- The node type check became shell: the job kind and the job event kind follow.
UPDATE jobs
SET data = json_set(data, '$.Kind', 'shell')
WHERE json_extract(data, '$.Kind') = 'check';

UPDATE job_events
SET data = json_set(data, '$.Kind', 'shell_output')
WHERE json_extract(data, '$.Kind') = 'check_output';
