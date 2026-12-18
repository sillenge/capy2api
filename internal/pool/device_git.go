package pool

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (w *worker) git(args []string, cwd string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = cwd
	out, e := cmd.Output()
	if e != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// root stays the account's immutable worktree base. A new jam may switch
// the fallback workspace, but an explicit path always resolves under root.
func (w *worker) currentWorkspace() string {
	w.gitMu.Lock()
	defer w.gitMu.Unlock()
	return valueOr(w.workspace, w.root)
}

func (w *worker) workspacePath(dir string) (string, bool) {
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(w.currentWorkspace(), dir)
	}
	dir = filepath.Clean(dir)
	rel, err := filepath.Rel(w.root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	// Upstream paths can name a not-yet-created directory. Reject symlink
	// components even when the final path does not exist yet.
	for path := dir; path != filepath.Clean(w.root); path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.IsDir() {
			return "", false
		}
	}
	return dir, true
}

func (w *worker) gitFacts(p map[string]any) map[string]any {
	cwd, ok := w.workspacePath(firstString(p, "dir"))
	if !ok {
		return failure("工作区路径无效")
	}
	head := w.git([]string{"rev-parse", "HEAD"}, cwd)
	branch := w.git([]string{"rev-parse", "--abbrev-ref", "HEAD"}, cwd)
	if branch == "" {
		branch = "HEAD"
	}
	dirty := w.git([]string{"status", "--porcelain"}, cwd) != ""
	ahead := 0
	if base := firstString(p, "base"); base != "" {
		n, _ := strconv.Atoi(w.git([]string{"rev-list", "--count", base + "..HEAD"}, cwd))
		ahead = n
	}
	lines := strings.Split(w.git([]string{"branch", "--format=%(refname:short)"}, cwd), "\n")
	branches := []string{}
	for _, v := range lines {
		if v != "" {
			branches = append(branches, v)
		}
	}
	if head == "" {
		return failure("工作区不是 Git 仓库")
	}
	return map[string]any{"kind": "git_facts", "branch": branch, "base": p["base"], "dirty": dirty, "ahead": ahead, "localBranches": branches, "isError": false}
}

func (w *worker) worktreeEnsure(p map[string]any) map[string]any {
	abs, ok := w.workspacePath(firstString(p, "root"))
	if !ok {
		return failure("无法解析工作区路径")
	}
	_, stat := os.Stat(filepath.Join(abs, ".git"))
	existed := stat == nil
	if e := os.MkdirAll(abs, 0700); e != nil {
		return failure("无法创建工作区")
	}
	if !existed {
		w.git([]string{"init", "-q"}, abs)
		w.git([]string{"-c", "user.name=capy", "-c", "user.email=capy@local", "commit", "-q", "--allow-empty", "-m", "init"}, abs)
		if w.git([]string{"rev-parse", "HEAD"}, abs) == "" {
			return failure("Git 工作区初始化失败")
		}
	}
	w.gitMu.Lock()
	w.workspace = abs
	w.gitMu.Unlock()
	return map[string]any{"root": abs, "created": !existed, "checkouts": []any{}}
}

func (w *worker) gitRoute(method string, u *url.URL, p map[string]any) (map[string]any, bool) {
	name := strings.TrimPrefix(u.Path, "/v1/git/")
	switch name {
	case "state":
		return w.gitState(), true
	case "events":
		return map[string]any{"status": "succeeded", "epoch": w.epoch, "events": []any{}}, true
	case "capture":
		return w.gitCapture(p), true
	case "log":
		return map[string]any{"status": "succeeded", "entries": []any{}}, true
	case "diff", "patch":
		return map[string]any{"status": "succeeded", "from": "", "to": "", "entries": []any{}, "truncated": false}, true
	case "files":
		return map[string]any{"status": "succeeded", "entries": []any{}, "truncated": false}, true
	case "blob", "resolve", "merge-base":
		return map[string]any{"status": "failed", "code": "Vm.NotFound", "message": "Unknown repo, object, or unresolvable pair"}, true
	}
	return nil, false
}

func (w *worker) gitState() map[string]any {
	w.gitMu.Lock()
	defer w.gitMu.Unlock()
	return w.gitStateLocked()
}

func (w *worker) gitStateLocked() map[string]any {
	repos := make([]any, 0, len(w.repos))
	for _, r := range w.repos {
		repos = append(repos, r)
	}
	return map[string]any{"status": "succeeded", "epoch": w.epoch, "seq": w.seq, "repos": repos}
}

func (w *worker) gitCapture(p map[string]any) map[string]any {
	raw, _ := p["repos"].([]any)
	if len(raw) == 0 {
		raw = []any{w.currentWorkspace()}
	}
	// Never hold the job or snapshot lock while waiting for Git subprocesses.
	updates := make(map[string]map[string]any)
	for _, v := range raw {
		dir, ok := v.(string)
		if !ok || dir == "" {
			continue
		}
		abs, ok := w.workspacePath(dir)
		if !ok {
			continue
		}
		if _, err := os.Lstat(filepath.Join(abs, ".git")); err != nil {
			continue
		}
		head := w.git([]string{"rev-parse", "HEAD"}, abs)
		if head == "" {
			continue
		}
		branch := w.git([]string{"rev-parse", "--abbrev-ref", "HEAD"}, abs)
		tree := w.git([]string{"rev-parse", "HEAD^{tree}"}, abs)
		rawStatus := w.git([]string{"status", "--porcelain"}, abs)
		dirty := []string{}
		for _, line := range strings.Split(rawStatus, "\n") {
			if strings.TrimSpace(line) != "" && len(line) > 3 {
				dirty = append(dirty, strings.TrimSpace(line[3:]))
			}
		}
		if len(dirty) > 500 {
			dirty = dirty[:500]
		}
		updates[abs] = map[string]any{"repo": abs, "branch": branch, "head": head, "tree": tree, "upstream": nil, "dirtyPaths": dirty}
	}
	w.gitMu.Lock()
	defer w.gitMu.Unlock()
	for path, repo := range updates {
		w.repos[path] = repo
	}
	w.seq++
	return w.gitStateLocked()
}
