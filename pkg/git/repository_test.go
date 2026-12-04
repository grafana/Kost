package git

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

const renamedContent = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: app
spec:
  replicas: 3
  template:
    spec:
      containers:
        - name: app
          image: app:1.0.0
`

type testRepo struct {
	t    *testing.T
	dir  string
	repo *gogit.Repository
	wt   *gogit.Worktree
}

func newTestRepo(t *testing.T) *testRepo {
	t.Helper()

	dir := t.TempDir()

	repo, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}

	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}

	return &testRepo{t: t, dir: dir, repo: repo, wt: wt}
}

func (r *testRepo) write(path, content string) {
	r.t.Helper()

	full := filepath.Join(r.dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *testRepo) remove(path string) {
	r.t.Helper()

	if err := os.Remove(filepath.Join(r.dir, path)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *testRepo) commit(msg string) string {
	r.t.Helper()

	if err := r.wt.AddWithOptions(&gogit.AddOptions{All: true}); err != nil {
		r.t.Fatal(err)
	}

	hash, err := r.wt.Commit(msg, &gogit.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@example.com", When: time.Now()},
	})
	if err != nil {
		r.t.Fatal(err)
	}

	return hash.String()
}

// setup creates a repository with two commits where the second one adds,
// modifies, deletes and renames files.
func setup(t *testing.T) (*testRepo, string, string) {
	t.Helper()

	r := newTestRepo(t)
	r.write("cluster-a/modified.yaml", "replicas: 1\n")
	r.write("cluster-a/deleted.yaml", "name: deleted\n")
	r.write("cluster-b/old-name.yaml", renamedContent)
	r.write("cluster-b/unchanged.yaml", "replicas: 1\n")
	oldCommit := r.commit("initial")

	r.write("cluster-a/modified.yaml", "replicas: 2\n")
	r.remove("cluster-a/deleted.yaml")
	r.remove("cluster-b/old-name.yaml")
	r.write("cluster-b/new-name.yaml", strings.Replace(renamedContent, "replicas: 3", "replicas: 4", 1))
	r.write("cluster-c/added.yaml", "name: added\n")
	newCommit := r.commit("changes")

	return r, oldCommit, newCommit
}

func TestGetCommit(t *testing.T) {
	r, oldCommit, newCommit := setup(t)
	repo := NewRepository(r.dir)
	ctx := context.Background()

	tests := map[string]string{
		"HEAD":   newCommit,
		"HEAD^":  oldCommit,
		"HEAD~1": oldCommit,
		"master": newCommit,
	}

	for ref, want := range tests {
		got, err := repo.GetCommit(ctx, ref)
		if err != nil {
			t.Fatalf("GetCommit(%q): %v", ref, err)
		}
		if got != want {
			t.Errorf("GetCommit(%q) = %s, want %s", ref, got, want)
		}
	}

	if _, err := repo.GetCommit(ctx, "does-not-exist"); err == nil {
		t.Error("expected error for unknown revision")
	}
}

func TestGetCommitFromSubdirectory(t *testing.T) {
	r, _, newCommit := setup(t)

	got, err := NewRepository(filepath.Join(r.dir, "cluster-a")).GetCommit(context.Background(), "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if got != newCommit {
		t.Errorf("GetCommit(HEAD) = %s, want %s", got, newCommit)
	}
}

func TestChangedFiles(t *testing.T) {
	r, oldCommit, newCommit := setup(t)

	got, err := NewRepository(r.dir).ChangedFiles(context.Background(), oldCommit, newCommit)
	if err != nil {
		t.Fatal(err)
	}

	want := ChangedFiles{
		Added:    []string{"cluster-c/added.yaml"},
		Modified: []string{"cluster-a/modified.yaml"},
		Deleted:  []string{"cluster-a/deleted.yaml"},
		Renamed:  map[string]string{"cluster-b/old-name.yaml": "cluster-b/new-name.yaml"},
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("ChangedFiles() = %+v, want %+v", got, want)
	}
}

// TestChangedFilesMatchesGitCLI checks parity with `git diff --name-status`,
// which this package used to shell out to.
func TestChangedFilesMatchesGitCLI(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found in PATH")
	}

	r, oldCommit, newCommit := setup(t)

	out, err := exec.Command("git", "-C", r.dir, "diff", "--name-status", oldCommit, newCommit).Output()
	if err != nil {
		t.Fatal(err)
	}

	want := ChangedFiles{Renamed: make(map[string]string)}
	s := bufio.NewScanner(bytes.NewReader(out))
	for s.Scan() {
		l := strings.Fields(s.Text())
		switch {
		case l[0] == "A":
			want.Added = append(want.Added, l[1])
		case l[0] == "M":
			want.Modified = append(want.Modified, l[1])
		case l[0] == "D":
			want.Deleted = append(want.Deleted, l[1])
		case l[0][0] == 'R':
			want.Renamed[l[1]] = l[2]
		}
	}

	got, err := NewRepository(r.dir).ChangedFiles(context.Background(), oldCommit, newCommit)
	if err != nil {
		t.Fatal(err)
	}

	for _, cf := range []*ChangedFiles{&got, &want} {
		sort.Strings(cf.Added)
		sort.Strings(cf.Modified)
		sort.Strings(cf.Deleted)
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("ChangedFiles() = %+v, git diff = %+v", got, want)
	}
}

func TestContents(t *testing.T) {
	r, oldCommit, newCommit := setup(t)
	repo := NewRepository(r.dir)
	ctx := context.Background()

	got, err := repo.Contents(ctx, oldCommit, "cluster-a/modified.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "replicas: 1\n" {
		t.Errorf("Contents(old) = %q", got)
	}

	got, err = repo.Contents(ctx, newCommit, "cluster-a/modified.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "replicas: 2\n" {
		t.Errorf("Contents(new) = %q", got)
	}

	if _, err := repo.Contents(ctx, newCommit, "cluster-a/deleted.yaml"); err == nil {
		t.Error("expected error for deleted file")
	}
}
