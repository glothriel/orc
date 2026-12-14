package dbos

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrUnreadableRecords is returned by MigrateWorkerKeys when an unfinished
// workflow run has a stored record that is not JSON.
var ErrUnreadableRecords = errors.New("unfinished workflow runs have records that cannot be read")

// MigrateWorkerKeys rewrites, in the DBOS records of unfinished workflow runs,
// the Go field key Edge to Worker and the output key edge to worker (the same
// keys migration 0005 of the orc database moves). The records are the step
// outputs (operation_outputs.output) and the inputs (workflow_status.inputs and,
// when the table exists, workflow_input.inputs). Call it before Launch, with
// the same URL as Config.DatabaseURL.
//
// It is idempotent and writes only values that change. It is best effort: a
// database DBOS has not created yet has nothing to migrate. When an unfinished
// workflow run has a record that is not JSON, nothing is written and the error
// wraps ErrUnreadableRecords and names the workflow run ids.
func MigrateWorkerKeys(ctx context.Context, databaseURL string) error {
	path, ok := strings.CutPrefix(databaseURL, "sqlite:")
	if !ok {
		return fmt.Errorf("migrate worker keys: %q is not a sqlite: URL", databaseURL)
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		return fmt.Errorf("migrate worker keys: %w", err)
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("migrate worker keys: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	bad := map[string]bool{}
	for _, t := range recordTables() {
		has, err := hasColumns(ctx, tx, t.table, t.columns())
		if err != nil {
			return err
		}
		if !has {
			continue
		}
		if err := migrateTable(ctx, tx, t, bad); err != nil {
			return err
		}
	}
	if len(bad) > 0 {
		ids := make([]string, 0, len(bad))
		for id := range bad {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		return fmt.Errorf("%w: %s", ErrUnreadableRecords, strings.Join(ids, ", "))
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migrate worker keys: %w", err)
	}
	return nil
}

// recordTable is a DBOS table with a value column of JSON.
type recordTable struct {
	table, key, value string
	// serialization is the column naming the format of the value, empty
	// when the table has none.
	serialization string
	// unfinished joins the table to workflow_status.
	unfinished bool
}

func (t recordTable) columns() []string {
	cols := []string{t.key, t.value}
	if t.serialization != "" {
		cols = append(cols, t.serialization)
	}
	return cols
}

func recordTables() []recordTable {
	return []recordTable{
		{table: "operation_outputs", key: "workflow_uuid", value: "output", serialization: "serialization", unfinished: true},
		{table: "workflow_status", key: "workflow_uuid", value: "inputs", serialization: "serialization"},
		{table: "workflow_input", key: "workflow_uuid", value: "inputs", unfinished: true},
	}
}

// unfinishedFilter selects the workflow runs DBOS still resumes.
const unfinishedFilter = `status IN ('PENDING', 'ENQUEUED', 'DELAYED', 'SUSPENDED')`

func hasColumns(ctx context.Context, tx *sql.Tx, table string, cols []string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, fmt.Errorf("migrate worker keys: table %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	have := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return false, fmt.Errorf("migrate worker keys: table %s: %w", table, err)
		}
		have[n] = true
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("migrate worker keys: table %s: %w", table, err)
	}
	for _, c := range cols {
		if !have[c] {
			return false, nil
		}
	}
	return true, nil
}

type record struct {
	id, value, serialization string
}

func migrateTable(ctx context.Context, tx *sql.Tx, t recordTable, bad map[string]bool) error {
	where := fmt.Sprintf(`t.%s IS NOT NULL`, t.value)
	if t.table == "workflow_status" {
		where += " AND t." + unfinishedFilter
	} else {
		where += fmt.Sprintf(` AND t.workflow_uuid IN (SELECT workflow_uuid FROM workflow_status WHERE %s)`, unfinishedFilter)
	}
	ser := "''"
	if t.serialization != "" {
		ser = "COALESCE(t." + t.serialization + ", '')"
	}
	q := fmt.Sprintf(`SELECT t.workflow_uuid, t.%s, %s FROM %s t WHERE %s`, t.value, ser, t.table, where) //nolint:gosec // identifiers are constants
	rows, err := tx.QueryContext(ctx, q)
	if err != nil {
		return fmt.Errorf("migrate worker keys: table %s: %w", t.table, err)
	}
	var recs []record
	for rows.Next() {
		var r record
		if err := rows.Scan(&r.id, &r.value, &r.serialization); err != nil {
			_ = rows.Close()
			return fmt.Errorf("migrate worker keys: table %s: %w", t.table, err)
		}
		recs = append(recs, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("migrate worker keys: table %s: %w", t.table, err)
	}
	_ = rows.Close()

	// the old value is matched too: a workflow run has many step outputs
	update := fmt.Sprintf(`UPDATE %s SET %s = ? WHERE workflow_uuid = ? AND %s = ?`, t.table, t.value, t.value) //nolint:gosec // identifiers are constants
	for _, r := range recs {
		out, changed, ok := rewriteRecord(r)
		if !ok {
			bad[r.id] = true
			continue
		}
		if !changed {
			continue
		}
		if _, err := tx.ExecContext(ctx, update, out, r.id, r.value); err != nil {
			return fmt.Errorf("migrate worker keys: table %s: %w", t.table, err)
		}
	}
	return nil
}

// rewriteRecord returns the stored text with the keys renamed. ok is false
// when the value cannot be parsed as JSON in its serialization.
func rewriteRecord(r record) (out string, changed, ok bool) {
	var raw []byte
	switch r.serialization {
	case "portable_json":
		raw = []byte(r.value)
	case "", "DBOS_JSON":
		if r.value == nilMarker {
			return r.value, false, true
		}
		b, err := base64.StdEncoding.DecodeString(r.value)
		if err != nil {
			return "", false, false
		}
		raw = b
	default:
		return "", false, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", false, false
	}
	if _, err := dec.Token(); err == nil {
		return "", false, false // trailing data
	}
	if !renameKeys(v) {
		return r.value, false, true
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", false, false
	}
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if r.serialization == "portable_json" {
		return string(b), true, true
	}
	return base64.StdEncoding.EncodeToString(b), true, true
}

// nilMarker is how DBOS stores a nil value in its default serialization.
const nilMarker = "__DBOS_NIL"

// renameKeys renames Edge to Worker at any depth, and edge to worker in the
// node outputs: the object under an Output key and each object under an
// Outputs key. It reports whether anything changed.
func renameKeys(v any) bool {
	changed := false
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			changed = renameKeys(e) || changed
		}
	case map[string]any:
		if moveKey(x, "Edge", "Worker") {
			changed = true
		}
		if out, ok := x["Output"].(map[string]any); ok && moveKey(out, "edge", "worker") {
			changed = true
		}
		if outs, ok := x["Outputs"].(map[string]any); ok {
			for _, o := range outs {
				if m, ok := o.(map[string]any); ok && moveKey(m, "edge", "worker") {
					changed = true
				}
			}
		}
		for _, e := range x {
			changed = renameKeys(e) || changed
		}
	}
	return changed
}

// moveKey renames from to to. It leaves an object alone that has both.
func moveKey(m map[string]any, from, to string) bool {
	val, ok := m[from]
	if !ok {
		return false
	}
	if _, has := m[to]; has {
		return false
	}
	m[to] = val
	delete(m, from)
	return true
}
