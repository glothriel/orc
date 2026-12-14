`env:NAME` is built in: it needs no plugin and no configuration, and works on the control plane, on a worker and in the CLI (`--password`). A ref whose environment variable is unset or empty is an error naming the variable.

The control plane and the worker are separate processes with their own environments: export the variable where the process that reads the ref runs.
