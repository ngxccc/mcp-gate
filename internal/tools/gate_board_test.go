package tools

import (
	"reflect"
	"testing"
)

func TestBuildGateBoardArgs(t *testing.T) {
	got, err := buildGateBoardArgs("/tmp/repo", "coder-1", false, []string{"task", "list", "--ready"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"--repo", "/tmp/repo", "--agent", "coder-1", "--json", "task", "list", "--ready"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	gotRaw, err := buildGateBoardArgs("/tmp/repo", "", true, []string{"status"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantRaw := []string{"--repo", "/tmp/repo", "status"}
	if !reflect.DeepEqual(gotRaw, wantRaw) {
		t.Fatalf("got %v, want %v", gotRaw, wantRaw)
	}

	if _, err := buildGateBoardArgs("/tmp/repo", "", false, nil); err == nil {
		t.Fatal("expected error for empty args")
	}
	if _, err := buildGateBoardArgs("/tmp/repo", "", false, []string{"ok\x00bad"}); err == nil {
		t.Fatal("expected error for NUL byte")
	}
}
