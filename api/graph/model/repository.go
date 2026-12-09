package model

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"

	"git.sr.ht/~sircmpwn/core-go/auth"
	"git.sr.ht/~sircmpwn/core-go/database"
	"git.sr.ht/~sircmpwn/core-go/model"
)

type Repository struct {
	ID          int       `json:"id"`
	RID         model.RID `json:"rid"`
	Created     time.Time `json:"created"`
	Updated     time.Time `json:"updated"`
	Name        string    `json:"name"`
	Description *string   `json:"description"`
	Readme      *string   `json:"readme"`

	Path       string
	OwnerID    int
	Visibility Visibility

	alias  string
	repo   *RepoWrapper
	fields *database.ModelFields
}

func (r *Repository) Select(ctx context.Context) sq.SelectBuilder {
	user := auth.ForContext(ctx)
	return database.
		Select(ctx, r.As("repository")).
		From(`repository`).
		LeftJoin(`access ON repository.id = access.repo_id`).
		Where(sq.Or{
			sq.Expr(`? IN (access.user_id, repository.owner_id)`, user.UserID),
			sq.Expr(`repository.visibility != 'PRIVATE'`),
		})
}

func RepositoryByID(ctx context.Context, id int) (*Repository, error) {
	repo := &Repository{}
	if err := database.WithTx(ctx, &sql.TxOptions{
		Isolation: 0,
		ReadOnly:  true,
	}, func(tx *sql.Tx) error {
		q := repo.Select(ctx).Where(`repository.id = ?`, id)
		row := q.RunWith(tx).QueryRowContext(ctx)
		return row.Scan(database.Scan(ctx, repo)...)
	}); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return repo, nil
}

func RepositoryByOwnerID(
	ctx context.Context,
	ownerId int,
	repoName string,
) (*Repository, error) {
	repo := &Repository{}
	if err := database.WithTx(ctx, &sql.TxOptions{
		Isolation: 0,
		ReadOnly:  true,
	}, func(tx *sql.Tx) error {
		q := repo.Select(ctx).
			Join(`"user" u ON u.id = repository.owner_id`).
			Where(`u.id = ?`, ownerId).
			Where(`repository.name = ?`, repoName)
		row := q.RunWith(tx).QueryRowContext(ctx)
		return row.Scan(database.Scan(ctx, repo)...)
	}); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return repo, nil
}

func RepositoryByOwner(
	ctx context.Context,
	ownerName string,
	repoName string,
) (*Repository, error) {
	repo := &Repository{}
	if err := database.WithTx(ctx, &sql.TxOptions{
		Isolation: 0,
		ReadOnly:  true,
	}, func(tx *sql.Tx) error {
		q := repo.Select(ctx).
			Join(`"user" u ON u.id = repository.owner_id`).
			Where(`u.username = ?`, ownerName).
			Where(`repository.name = ?`, repoName)
		row := q.RunWith(tx).QueryRowContext(ctx)
		return row.Scan(database.Scan(ctx, repo)...)
	}); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return repo, nil
}

func (r *Repository) Repo() *RepoWrapper {
	if r.repo != nil {
		return r.repo
	}
	repo, err := git.PlainOpen(r.Path)
	if err != nil {
		panic(err)
	}
	r.repo = WrapRepo(r, repo)
	return r.repo
}

func (r *Repository) Head() *Reference {
	r.Repo().Lock()
	ref, err := r.Repo().Head()
	r.repo.Unlock()
	if err != nil {
		if err == plumbing.ErrReferenceNotFound {
			return nil
		}
		panic(err)
	}
	return &Reference{Ref: ref, Repo: r}
}

func (r *Repository) As(alias string) *Repository {
	r.alias = alias
	return r
}

func (r *Repository) Alias() string {
	return r.alias
}

func (r *Repository) Table() string {
	return "repository"
}

func (r *Repository) Fields() *database.ModelFields {
	if r.fields != nil {
		return r.fields
	}
	r.fields = &database.ModelFields{
		Fields: []*database.FieldMap{
			{SQL: "id", GQL: "id", Ptr: &r.ID},
			{SQL: "created", GQL: "created", Ptr: &r.Created},
			{SQL: "updated", GQL: "updated", Ptr: &r.Updated},
			{SQL: "name", GQL: "name", Ptr: &r.Name},
			{SQL: "description", GQL: "description", Ptr: &r.Description},
			{SQL: "visibility", GQL: "visibility", Ptr: &r.Visibility},
			{SQL: "readme", GQL: "readme", Ptr: &r.Readme},

			// Always fetch:
			{SQL: "id", GQL: "", Ptr: &r.ID},
			{SQL: "rid", GQL: "", Ptr: &r.RID},
			{SQL: "path", GQL: "", Ptr: &r.Path},
			{SQL: "owner_id", GQL: "", Ptr: &r.OwnerID},
			{SQL: "updated", GQL: "", Ptr: &r.Updated},
		},
	}
	return r.fields
}

func (r *Repository) QueryWithCursor(ctx context.Context,
	runner sq.BaseRunner, q sq.SelectBuilder,
	cur *model.Cursor) ([]*Repository, *model.Cursor) {
	var (
		err  error
		rows *sql.Rows
	)

	if cur.Next != "" {
		ts, _ := strconv.ParseInt(cur.Next, 10, 64)
		updated := time.UnixMicro(ts).UTC()
		q = q.Where(database.WithAlias(r.alias, "updated")+"<= ?", updated)
	}
	q = q.
		OrderBy(database.WithAlias(r.alias, "updated") + " DESC").
		Limit(uint64(cur.Count + 1))

	if rows, err = q.RunWith(runner).QueryContext(ctx); err != nil {
		panic(err)
	}
	defer rows.Close()

	var repos []*Repository
	for rows.Next() {
		var repo Repository
		if err := rows.Scan(database.Scan(ctx, &repo)...); err != nil {
			panic(err)
		}
		repos = append(repos, &repo)
	}

	if len(repos) > cur.Count {
		cur = &model.Cursor{
			Count:  cur.Count,
			Next:   strconv.FormatInt(repos[len(repos)-1].Updated.UnixMicro(), 10),
			Search: cur.Search,
		}
		repos = repos[:cur.Count]
	} else {
		cur = nil
	}

	return repos, cur
}

func (r *Repository) DefaultSearch(query sq.SelectBuilder,
	term string) (sq.SelectBuilder, error) {
	name := database.WithAlias(r.alias, "name")
	desc := database.WithAlias(r.alias, "description")
	return query.
		Where(sq.Or{
			sq.Expr(name+` ILIKE '%' || ? || '%'`, term),
			sq.Expr(desc+` ILIKE '%' || ? || '%'`, term),
		}), nil
}

func (r *Repository) GitCmd(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", r.Path}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	output, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		msg := ""
		if errors.As(err, &exitErr) {
			msg = strings.TrimSpace(string(exitErr.Stderr))
		}
		if msg != "" {
			return "", fmt.Errorf("git %#v: %w: %s", args, err, msg)
		}
		return "", fmt.Errorf("git %#v: %w", args, err)
	}
	return string(output), nil
}
