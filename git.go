package findachangelog

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const (
	gitWaitDelay  = 10 * time.Second
	maxGitMessage = 2000
)

var credRe = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*)://[^/\s:@]+:[^@\s/]+@`)

func defaultGitCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	// Transport helpers can outlive git and hold its output pipe open.
	cmd.WaitDelay = gitWaitDelay
	return cmd
}

func (r *Resolver) git(ctx context.Context, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var cmd *exec.Cmd
	if r.GitCommand != nil {
		cmd = r.GitCommand(ctx, args...)
	} else {
		cmd = defaultGitCommand(ctx, args...)
		r.authenticateGit(cmd)
	}
	out, err := cmd.CombinedOutput()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(out))
	if err != nil {
		// Credentials embedded in a URL must not reach the logs.
		text = credRe.ReplaceAllString(text, "$1://")
		return "", fmt.Errorf("git: %w: %s", err, text[max(0, len(text)-maxGitMessage):])
	}
	return text, nil
}

// checkout is a repository holding a single fetched tag.
type checkout struct {
	r   *Resolver
	dir string
}

func (c checkout) git(ctx context.Context, args ...string) (string, error) {
	return c.r.git(ctx, append([]string{"-C", c.dir}, args...)...)
}

func (r *Resolver) fetchTag(ctx context.Context, url, dir, tag string) (checkout, error) {
	c := checkout{r: r, dir: dir}
	if _, err := r.git(ctx, "init", "-q", dir); err != nil {
		return c, err
	}
	_, err := c.git(ctx, "fetch", "--depth", "1", "--no-tags", url, "+refs/tags/"+tag+":refs/tags/"+tag)
	return c, err
}

// tagMessage returns "" for a lightweight tag.
func (c checkout) tagMessage(ctx context.Context, tag string) (string, error) {
	kind, err := c.git(ctx, "cat-file", "-t", tag)
	if err != nil || kind != "tag" {
		return "", err
	}
	out, err := c.git(ctx, "cat-file", "tag", tag)
	if err != nil {
		return "", err
	}
	// The message follows the first blank line; a signature is not part of it.
	_, msg, _ := strings.Cut(out, "\n\n")
	if i := strings.Index(msg, "\n-----BEGIN "); i >= 0 {
		msg = msg[:i]
	}
	return strings.TrimSpace(msg), nil
}

func (c checkout) showFile(ctx context.Context, ref, path string) (string, error) {
	return c.git(ctx, "show", ref+":"+path)
}

func (r *Resolver) lsRemote(ctx context.Context, url string, patterns ...string) (map[string]bool, error) {
	out, err := r.git(ctx, append([]string{"ls-remote", url}, patterns...)...)
	if err != nil {
		return nil, err
	}
	refs := make(map[string]bool, len(patterns))
	for line := range strings.SplitSeq(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			refs[f[1]] = true
		}
	}
	return refs, nil
}
