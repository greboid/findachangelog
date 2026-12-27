package findachangelog

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain isolates the git CLI from the developer's own configuration.
func TestMain(m *testing.M) {
	for _, v := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT",
		"GIT_TEMPLATE_DIR", "GIT_EXEC_PATH"} {
		os.Unsetenv(v)
	}
	os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Exit(m.Run())
}

type memCache map[string][]byte

func (c memCache) Get(_ context.Context, key string, _ time.Duration) ([]byte, bool, error) {
	payload, ok := c[key]
	return payload, ok, nil
}

func (c memCache) Put(_ context.Context, key string, payload []byte) error {
	c[key] = payload
	return nil
}

func TestGitErrorSanitised(t *testing.T) {
	_, err := (&Resolver{}).lsRemote(context.Background(), "https://bot:sekrit-token@127.0.0.1:1/o/r.git", "refs/tags/*")
	if err == nil || strings.Contains(err.Error(), "sekrit-token") {
		t.Fatalf("err = %v; want a failure without the credential", err)
	}
}

func TestGitCommandOverride(t *testing.T) {
	dir := newUpstream(t)
	calls := 0
	r := &Resolver{GitCommand: func(ctx context.Context, args ...string) *exec.Cmd {
		calls++
		return exec.CommandContext(ctx, "git", args...)
	}}
	if got, err := r.pickTag(t.Context(), &repo{git: dir}, "1.1.0"); err != nil || got != "v1.1.0" || calls != 1 {
		t.Fatalf("pickTag = %q, %v after %d calls", got, err, calls)
	}
	r.GitCommand = func(ctx context.Context, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, filepath.Join(dir, "missing"))
	}
	if got, err := r.pickTag(t.Context(), &repo{git: dir}, "1.1.0"); got != "" || err == nil {
		t.Fatalf("pickTag with a failing command = %q, %v", got, err)
	}
}
