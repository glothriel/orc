package jira

import (
	"bytes"
	"encoding/json"
	"fmt"

	"orc/internal/core"
)

// readParamKeys returns the parameters of the capability jira.read; the
// definition and the parameter check read the same list.
func readParamKeys() []core.Key {
	return []core.Key{
		{Name: "jql", Kind: core.KindString, Required: true, Meaning: "the scope: every search is `(<jql>) AND (<the agent's jql>)`, and an issue is read only if it matches it"},
	}
}

// writeParamKeys are the parameters of the capability jira.write.
func writeParamKeys() []core.Key {
	return []core.Key{
		{Name: "issues", Kind: core.KindStringList, Required: true, Meaning: "the only issues the tools touch (`PROJ-123`)"},
		{Name: "comment", Kind: core.KindBool, Meaning: "offers `jira_add_comment`"},
		{Name: "labels", Kind: core.KindBool, Meaning: "offers `jira_update_labels`"},
		{Name: "fields", Kind: core.KindStringList, Meaning: "field ids or names the agent may edit; a non-empty list offers `jira_editable_fields` and `jira_edit_fields`"},
	}
}

// checkParams checks the raw parameters of a capability against its keys:
// the names, the required ones and the JSON type of each value. Empty and
// null parameters count as none.
func checkParams(capability string, keys []core.Key, raw json.RawMessage) error {
	got := map[string]json.RawMessage{}
	if s := bytes.TrimSpace(raw); len(s) > 0 && string(s) != "null" {
		if err := json.Unmarshal(s, &got); err != nil {
			return fmt.Errorf("%s: parameters: %w", capability, err)
		}
	}
	known := map[string]core.Key{}
	for _, k := range keys {
		known[k.Name] = k
		if _, ok := got[k.Name]; k.Required && !ok {
			return fmt.Errorf("%s: parameter %s is required", capability, k.Name)
		}
	}
	for name, v := range got {
		k, ok := known[name]
		if !ok {
			return fmt.Errorf("%s: parameters: unknown parameter %q", capability, name)
		}
		if !jsonHasKind(v, k.Kind) {
			return fmt.Errorf("%s: parameter %s must be %s", capability, name, k.Kind)
		}
	}
	return nil
}

func jsonHasKind(v json.RawMessage, k core.Kind) bool {
	switch k {
	case core.KindString:
		var s string
		return json.Unmarshal(v, &s) == nil
	case core.KindStringList:
		var l []string
		return json.Unmarshal(v, &l) == nil
	case core.KindBool:
		var b bool
		return json.Unmarshal(v, &b) == nil
	}
	return true
}
