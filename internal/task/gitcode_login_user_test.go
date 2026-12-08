package task

import "testing"

func TestValidGitCodeLoginUser(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want bool
	}{{`null`, false}, {`{}`, false}, {`not-json`, false}, {`{"username":""}`, false}, {`{"id":0}`, false}, {`{"username":"test"}`, true}, {`{"id":42}`, true}} {
		if got := validGitCodeLoginUser(tc.raw); got != tc.want {
			t.Fatalf("%s => %v", tc.raw, got)
		}
	}
}
