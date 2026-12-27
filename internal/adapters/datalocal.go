// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"context"
	"os"

	"github.com/edgar4/thawtest/internal/workspace"
	"github.com/edgar4/thawtest/pkg/sdk"
)

var _ sdk.Environment = DataLocal{}

func (e DataLocal) Prepare(_ context.Context, req sdk.PrepareRequest) (sdk.Workspace, error) {
	parent, err := os.OpenRoot(e.Dir)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	w, err := workspace.Create(parent, req.RunID, req.Token, req.MaxBytes, req.MaxFiles)
	if err != nil {
		return nil, err
	}
	return w, nil
}

func (e DataLocal) Inspect(_ context.Context, id sdk.Identity) (sdk.Ownership, error) {
	parent, err := os.OpenRoot(e.Dir)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	return workspace.Inspect(parent, id.RunID, id.Token)
}

func (e DataLocal) Destroy(ctx context.Context, id sdk.Identity) error {
	parent, err := os.OpenRoot(e.Dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	return workspace.Destroy(ctx, parent, id.RunID, id.Token)
}
