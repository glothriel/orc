package jira

import "testing"

func TestScoped(t *testing.T) {
	tests := []struct {
		name, scope, jql, want string
		wantErr                bool
	}{
		{"both", "project = A", "status = Open", "(project = A) AND (status = Open)", false},
		{"empty jql", "project = A", "", "project = A", false},
		{"empty scope", "", "status = Open", "status = Open", false},
		{"both empty", "", "", "", false},
		{"unclosed", "project = A", "(a = 1", "", true},
		{"below zero", "project = A", "a = 1) OR (b = 2", "", true},
		{"order by", "p = A", "a = 1 ORDER BY created", "", true},
		{"order by lower spaced", "p = A", "a = 1 order \n  by created", "", true},
		{"order by mixed", "", "a = 1 Order By key", "", true},
		{"paren in double quotes", "p = A", `summary ~ "a (b"`, `(p = A) AND (summary ~ "a (b")`, false},
		{"paren in single quotes", "p = A", `summary ~ 'a ) b'`, `(p = A) AND (summary ~ 'a ) b')`, false},
		{"order by in quotes", "p = A", `summary ~ "order by x"`, `(p = A) AND (summary ~ "order by x")`, false},
		{"escaped quote", "p = A", `summary ~ "a \" ) order by"`, `(p = A) AND (summary ~ "a \" ) order by")`, false},
		{"escaped quote single", "p = A", `summary ~ 'a \' ('`, `(p = A) AND (summary ~ 'a \' (')`, false},
		{"escaped backslash end", "p = A", `summary ~ "a\\" AND (b = 1)`, `(p = A) AND (summary ~ "a\\" AND (b = 1))`, false},
		{"unterminated", "p = A", `summary ~ "abc`, "", true},
		{"orderly is not order by", "", "orderly = 1", "orderly = 1", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Scoped(tt.scope, tt.jql)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestKeyInScope(t *testing.T) {
	tests := []struct {
		scope, key, want string
		wantErr          bool
	}{
		{"project = A", "A-1", "key = A-1 AND (project = A)", false},
		{"", "PROJ-123", "key = PROJ-123", false},
		{"p = A", "proj-1", "", true},
		{"p = A", "PROJ", "", true},
		{"p = A", "PROJ-1 OR 1=1", "", true},
		{"p = A", "", "", true},
	}
	for _, tt := range tests {
		got, err := KeyInScope(tt.scope, tt.key)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("KeyInScope(%q, %q) = %q, %v", tt.scope, tt.key, got, err)
		}
	}
}

func TestOrder(t *testing.T) {
	for _, n := range []string{"updated", "created", "key"} {
		if got, err := Order(n); err != nil || got != n {
			t.Errorf("Order(%q) = %q, %v", n, got, err)
		}
	}
	for _, n := range []string{"", "summary", "UPDATED"} {
		if _, err := Order(n); err == nil {
			t.Errorf("Order(%q) accepted", n)
		}
	}
}
