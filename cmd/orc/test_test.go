package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOrcTest(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantOut    []string
		wantErrOut []string
	}{
		{"pass with a plugin node", []string{"test", "testdata/tests/pass"}, 0,
			[]string{"notify > comments after the build", "1 passed, 0 failed"}, nil},
		{"pass by file", []string{"test", "testdata/tests/pass/notify.test.js"}, 0, []string{"1 passed, 0 failed"}, nil},
		{"fail", []string{"test", "testdata/tests/fail"}, 1,
			[]string{"FAIL ", "ok   ", "1 passed, 2 failed"}, []string{"tests failed: 2 failed"}},
		{"no path", []string{"test"}, 1, nil, []string{"expected at least one <file|dir> argument"}},
		{"missing path", []string{"test", "testdata/tests/nope"}, 1, nil, []string{"testdata/tests/nope"}},
		{"no test file", []string{"test", "testdata/tests/empty"}, 1, nil, []string{"no .test.js file"}},
		{"validate ignores js", []string{"validate", "testdata/tests/pass"}, 0, []string{"ok notify "}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := run(append([]string{"orc"}, tt.args...), &out, &errOut)
			require.Equal(t, tt.wantCode, code, out.String()+errOut.String())
			for _, w := range tt.wantOut {
				require.Contains(t, out.String(), w)
			}
			for _, w := range tt.wantErrOut {
				require.Contains(t, errOut.String(), w)
			}
		})
	}
}
