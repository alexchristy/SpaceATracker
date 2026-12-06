// Package store contains adapters for connecting to external store solutions including but not limited to databases, buckets, etc.
package store

import "errors"

//go:generate go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1 generate -f ../../db/sqlc.yaml

var ErrDocumentExists = errors.New("document already exists")
