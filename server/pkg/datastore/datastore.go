package datastore

import (
	"context"

	"github.com/qall-project/qall-registry/server/pkg/object"
)

type DataStore interface {
	PutTag(ctx context.Context, tag object.Tag) error
	PutTags(ctx context.Context, tags []object.Tag) error
	ResolveTag(ctx context.Context, name, version string) (string, bool, error)
	ListTags(ctx context.Context, name string) ([]object.Tag, error)
	DeleteTag(ctx context.Context, name, version string) (bool, error)
	Migrate(ctx context.Context) error
}
