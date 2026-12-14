// Helpers of the demo workflow, available in every expression and script.

// validatePlan checks the planner's tasks against the repositories: known
// repositories, unique ids, known dependencies. It returns the script
// result: port "ok" with vars.tasks, or port "invalid" with the errors.
function validatePlan(tasks, repositories) {
  var errors = [];
  var repos = (repositories || []).map(function (r) { return r.repo; });
  var ids = {};
  (tasks || []).forEach(function (t) {
    if (ids[t.id]) { errors.push("duplicate task id " + t.id); }
    ids[t.id] = true;
    if (repos.indexOf(t.repo) < 0) { errors.push(t.id + ": unknown repository " + t.repo); }
  });
  (tasks || []).forEach(function (t) {
    (t.depends_on || []).forEach(function (d) {
      if (!ids[d]) { errors.push(t.id + ": unknown dependency " + d); }
    });
  });
  if (!(tasks || []).length) { errors.push("the plan has no tasks"); }
  if (errors.length) { return { port: "invalid", output: errors }; }
  return { port: "ok", vars: { tasks: tasks } };
}

// renderResults lists the pull requests of the finished tasks.
function renderResults(results) {
  return Object.keys(results || {}).sort().map(function (k) {
    return "- " + k + ": " + results[k].repo + "#" + results[k].pr;
  }).join("\n");
}
