package git

import (
	"context"
	"fmt"
	"io"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/utils/merkletrie"
)

// renameScore matches git's default similarity threshold for rename detection.
const renameScore = 50

type Repository struct {
	wd string
}

func NewRepository(path string) Repository {
	return Repository{wd: path}
}

type ChangedFiles struct {
	Added    []string
	Modified []string
	Deleted  []string
	Renamed  map[string]string
}

func (r Repository) open() (*gogit.Repository, error) {
	repo, err := gogit.PlainOpenWithOptions(r.wd, &gogit.PlainOpenOptions{
		DetectDotGit:          true,
		EnableDotGitCommonDir: true,
	})
	if err != nil {
		return nil, fmt.Errorf("opening git repository %s: %w", r.wd, err)
	}

	return repo, nil
}

func (r Repository) GetCommit(_ context.Context, ref string) (string, error) {
	repo, err := r.open()
	if err != nil {
		return "", err
	}

	hash, err := repo.ResolveRevision(plumbing.Revision(ref))
	if err != nil {
		return "", fmt.Errorf("resolving revision %s: %w", ref, err)
	}

	return hash.String(), nil
}

func (r Repository) ChangedFiles(ctx context.Context, oldCommit string, newCommit string) (ChangedFiles, error) {
	cf := ChangedFiles{
		Renamed: make(map[string]string),
	}

	repo, err := r.open()
	if err != nil {
		return cf, err
	}

	oldTree, err := commitTree(repo, oldCommit)
	if err != nil {
		return cf, err
	}

	newTree, err := commitTree(repo, newCommit)
	if err != nil {
		return cf, err
	}

	changes, err := object.DiffTreeWithOptions(ctx, oldTree, newTree, &object.DiffTreeOptions{
		DetectRenames: true,
		RenameScore:   renameScore,
	})
	if err != nil {
		return cf, fmt.Errorf("diffing %s and %s: %w", oldCommit, newCommit, err)
	}

	for _, c := range changes {
		if c.From.Name != "" && c.To.Name != "" && c.From.Name != c.To.Name {
			cf.Renamed[c.From.Name] = c.To.Name
			continue
		}

		action, err := c.Action()
		if err != nil {
			return cf, fmt.Errorf("getting change action: %w", err)
		}

		switch action {
		case merkletrie.Insert:
			cf.Added = append(cf.Added, c.To.Name)
		case merkletrie.Modify:
			cf.Modified = append(cf.Modified, c.To.Name)
		case merkletrie.Delete:
			cf.Deleted = append(cf.Deleted, c.From.Name)
		}
	}

	return cf, nil
}

func (r Repository) Contents(_ context.Context, head, path string) ([]byte, error) {
	repo, err := r.open()
	if err != nil {
		return nil, err
	}

	tree, err := commitTree(repo, head)
	if err != nil {
		return nil, err
	}

	f, err := tree.File(path)
	if err != nil {
		return nil, fmt.Errorf("getting %s at %s: %w", path, head, err)
	}

	rd, err := f.Reader()
	if err != nil {
		return nil, fmt.Errorf("reading %s at %s: %w", path, head, err)
	}
	defer func() { _ = rd.Close() }()

	return io.ReadAll(rd)
}

func commitTree(repo *gogit.Repository, rev string) (*object.Tree, error) {
	hash, err := repo.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		return nil, fmt.Errorf("resolving revision %s: %w", rev, err)
	}

	commit, err := repo.CommitObject(*hash)
	if err != nil {
		return nil, fmt.Errorf("getting commit %s: %w", hash, err)
	}

	tree, err := commit.Tree()
	if err != nil {
		return nil, fmt.Errorf("getting tree for commit %s: %w", hash, err)
	}

	return tree, nil
}
