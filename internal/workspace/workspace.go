// Package workspace checks out a PR's head commit into a throwaway git worktree, so the reviewers can read the
// surrounding code. Clones are cached (partial clones, blobs fetched on demand) under the cache dir. Git uses the
// protocol gh is set to (`gh config get git_protocol`) and, over HTTPS, gh's own login, so `gh auth login` is all
// it needs.
package workspace

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type Workspace struct {
	Dir     string
	Guides  []Guide // the repo's review guides on the PR's base branch
	repoDir string
}

// Guide is one of the repo's own review guides: a Claude Code skill in .claude/skills on the base branch.
type Guide struct {
	Name        string
	Description string // what its SKILL.md says it is for
	Path        string // its folder, e.g. .claude/skills/terragrunt-best-practices
}

var (
	locksMu sync.Mutex
	locks   = map[string]*sync.Mutex{}
)

// repoLock serializes git operations on one cached clone (two reviews of the same repo can run at once).
func repoLock(repo string) *sync.Mutex {
	locksMu.Lock()
	defer locksMu.Unlock()
	if locks[repo] == nil {
		locks[repo] = &sync.Mutex{}
	}
	return locks[repo]
}

// Prepare checks out the PR's head commit, and fetches its base branch to origin/<base> for the guides the repo keeps
// there (see Workspace.Guides).
func Prepare(ctx context.Context, cacheDir, repo string, number int, sha, base string) (*Workspace, error) {
	repoDir := filepath.Join(cacheDir, "repos", repo)
	dir := filepath.Join(cacheDir, "work", fmt.Sprintf("%s-%d-%.12s", strings.ReplaceAll(repo, "/", "-"), number, sha))

	l := repoLock(repo)
	l.Lock()
	defer l.Unlock()

	// The clones hold private source, so the cache is the user's own to read. This runs before the clone check and
	// not inside it, because MkdirAll sets the mode only on folders it creates: a cache left at 0755 by an earlier
	// version has its repositories already, so the branch below is the one path that would never reach it.
	if err := os.MkdirAll(filepath.Dir(repoDir), 0o700); err != nil {
		return nil, err
	}
	// cacheDir is the one that matters — 0700 on it stops anyone else walking in, whatever the modes below it,
	// and "work" is made by git with the umask rather than by us — but each folder we own is tightened as well.
	for _, d := range []string{cacheDir, filepath.Join(cacheDir, "repos"), filepath.Dir(repoDir),
		filepath.Join(cacheDir, "work")} {
		if err := os.Chmod(d, 0o700); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}

	if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
		if err := git(ctx, "", "clone", "--quiet", "--filter=blob:none", "--no-checkout",
			cloneURL(ghProtocol(ctx), repo), repoDir); err != nil {
			return nil, err
		}
	}
	if err := git(ctx, repoDir, "fetch", "--quiet", "--filter=blob:none", "origin", fmt.Sprintf("pull/%d/head", number)); err != nil {
		return nil, err
	}
	_ = os.RemoveAll(dir)
	_ = git(ctx, repoDir, "worktree", "prune")
	// core.symlinks=false writes a committed symlink as a plain file holding its target's path, rather than a live
	// link. A PR that commits `notes.md -> ~/.ssh/id_ed25519` is then read as that text, not the key it points at, so
	// untrusted PR content cannot reach a file outside the checkout this way (GHSA-qc4c-5hr3-rr6x).
	if err := git(ctx, repoDir, "-c", "core.symlinks=false", "worktree", "add", "--quiet", "--detach", dir, sha); err != nil {
		return nil, err
	}
	ws := &Workspace{Dir: dir, repoDir: repoDir}
	// The guides are read from the base branch, not the checkout: a PR mustn't change the rules it is reviewed by.
	if base != "" && git(ctx, repoDir, "fetch", "--quiet", "--filter=blob:none", "origin",
		"+refs/heads/"+base+":refs/remotes/origin/"+base) == nil {
		ws.Guides = guides(ctx, repoDir, "refs/remotes/origin/"+base)
	}
	return ws, nil
}

// maxGuides keeps a repo with many skills from crowding the prompt.
const maxGuides = 20

// guides lists the skills in .claude/skills at ref, with the name and description their SKILL.md gives.
func guides(ctx context.Context, repoDir, ref string) []Guide {
	out, err := gitOutput(ctx, repoDir, "ls-tree", "-r", "--name-only", ref, "--", ".claude/skills/")
	if err != nil {
		return nil
	}
	var gs []Guide
	for _, p := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		parts := strings.Split(p, "/")
		if len(parts) != 4 || parts[3] != "SKILL.md" {
			continue
		}
		text, err := gitOutput(ctx, repoDir, "show", ref+":"+p)
		if err != nil {
			continue
		}
		name, desc := skillMeta(string(text))
		gs = append(gs, Guide{Name: cmp.Or(name, parts[2]), Description: desc, Path: path.Dir(p)})
		if len(gs) == maxGuides {
			break
		}
	}
	return gs
}

// skillMeta reads name and description from a SKILL.md's front matter: plain, quoted or folded (>, |) values.
func skillMeta(text string) (name, desc string) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", ""
	}
	values := map[string]string{}
	for i := 1; i < len(lines) && strings.TrimSpace(lines[i]) != "---"; i++ {
		key, value, ok := strings.Cut(lines[i], ":")
		if !ok || strings.HasPrefix(key, " ") || strings.HasPrefix(key, "\t") {
			continue
		}
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, ">") || strings.HasPrefix(value, "|") {
			var more []string
			for i+1 < len(lines) && (strings.HasPrefix(lines[i+1], " ") || strings.HasPrefix(lines[i+1], "\t")) {
				i++
				more = append(more, strings.TrimSpace(lines[i]))
			}
			value = strings.Join(more, " ")
		}
		values[strings.TrimSpace(key)] = strings.Trim(value, `"'`)
	}
	desc = values["description"]
	if utf8.RuneCountInString(desc) > maxDescription {
		desc = string([]rune(desc)[:maxDescription]) + "…"
	}
	return values["name"], desc
}

// maxDescription is how much of a guide's description the prompts show.
const maxDescription = 400

func (w *Workspace) Cleanup() {
	_ = git(context.Background(), w.repoDir, "worktree", "remove", "--force", w.Dir)
	_ = os.RemoveAll(w.Dir)
}

// ghProtocol is the git protocol gh is set to use for github.com: "ssh" or "https" (its default).
func ghProtocol(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "gh", "config", "get", "git_protocol", "-h", "github.com").Output()
	if err != nil {
		return "https"
	}
	return strings.TrimSpace(string(out))
}

func cloneURL(protocol, repo string) string {
	if protocol == "ssh" {
		return "git@github.com:" + repo + ".git"
	}
	return "https://github.com/" + repo + ".git"
}

// credentials makes git ask gh for github.com HTTPS credentials (what `gh auth setup-git` would configure), without
// changing your git config. The empty helper first clears any other helper, such as a keychain with stale tokens.
var credentials = []string{"-c", "credential.https://github.com.helper=", "-c",
	"credential.https://github.com.helper=!gh auth git-credential"}

// A connection that goes quiet when the laptop sleeps or changes networks still looks open, and git would wait on it
// for good, holding the repository's lock and with it every review of that repository. So over HTTPS git gives up
// below 1 KB/s for a minute, and over SSH the keepalives drop a connection after a minute without an answer.
var stalls = []string{"-c", "http.lowSpeedLimit=1000", "-c", "http.lowSpeedTime=60"}

const sshCommand = "ssh -o BatchMode=yes -o ConnectTimeout=30 -o ServerAliveInterval=15 -o ServerAliveCountMax=4"

// gitTimeout is the backstop for whatever the above misses. A PR's fetch takes seconds, and a first clone (blobs come
// on demand) a few minutes at most.
const gitTimeout = 15 * time.Minute

func git(ctx context.Context, dir string, args ...string) error {
	_, err := gitOutput(ctx, dir, args...)
	return err
}

func gitOutput(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, gitTimeout, fmt.Errorf("no answer in %v", gitTimeout))
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", slices.Concat(credentials, stalls, args)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_SSH_COMMAND="+sshCommand)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 2 * time.Second // a killed git can leave its ssh behind, still holding stderr
	if err := cmd.Run(); err != nil {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		return nil, fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
