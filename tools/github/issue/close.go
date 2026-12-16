package issue

import (
	"context"
	"io"

	"github.com/google/go-github/v93/github"
)

const noPlansLabel = "no plans"

func Close(ctx context.Context, client *github.Client, owner, repository string, data []byte, out ...io.Writer) error {
	current, err := newState(client, owner, repository, data, out...)
	if err != nil {
		return err
	}
	if !current.handles("closed") || current.event.stateReason != "not_planned" {
		return nil
	}
	current.changes = append(current.changes, labelChange{add: true, label: noPlansLabel})
	return current.apply(ctx)
}

func Reopen(ctx context.Context, client *github.Client, owner, repository string, data []byte, out ...io.Writer) error {
	current, err := newState(client, owner, repository, data, out...)
	if err != nil {
		return err
	}
	if !current.handles("reopened") {
		return nil
	}
	current.changes = append(current.changes, labelChange{label: noPlansLabel})
	return current.apply(ctx)
}
