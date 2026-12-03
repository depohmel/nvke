// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/nvke/controller/api"
	"github.com/dsx-ai-factory/nvke/controller/test/e2e/internal/nvke"
)

// fakeLifecycle answers CreateCluster and GetByName from fixed values. The
// wait and delete methods are not reached by createListedCluster.
type fakeLifecycle struct {
	created   *api.Cluster
	createErr error
	listed    *api.Cluster
	listErr   error
	listCalls int
}

func (f *fakeLifecycle) CreateCluster(context.Context, nvke.ClusterSpec) (*api.Cluster, error) {
	return f.created, f.createErr
}

func (f *fakeLifecycle) GetByName(context.Context, string) (*api.Cluster, error) {
	f.listCalls++
	return f.listed, f.listErr
}

func (f *fakeLifecycle) WaitForClusterReady(context.Context, openapi_types.UUID) (*api.Cluster, error) {
	return nil, errors.New("not used")
}

func (f *fakeLifecycle) DeleteCluster(context.Context, openapi_types.UUID) error {
	return errors.New("not used")
}

func (f *fakeLifecycle) WaitForClusterDeleted(context.Context, openapi_types.UUID) error {
	return errors.New("not used")
}

func testCluster(name string) *api.Cluster {
	return &api.Cluster{ID: uuid.New(), Name: name}
}

// A create the controller accepted is returned even when the list check after
// it fails, so the caller can record it for cleanup. Before this, the accepted
// cluster was a local in initCluster and was lost on that path.
func TestUnit_CreateListedClusterReturnsAcceptedCluster(t *testing.T) {
	created := testCluster("e2e-nico-forge-1")
	other := testCluster("e2e-nico-forge-1")

	tests := []struct {
		name         string
		lc           *fakeLifecycle
		wantAccepted *api.Cluster
		wantErr      string
		wantList     int
	}{
		{
			name:     "create fails: nothing accepted, no list",
			lc:       &fakeLifecycle{createErr: errors.New("400 Bad Request")},
			wantErr:  "creating the cluster: 400 Bad Request",
			wantList: 0,
		},
		{
			name:     "create returns no cluster: nothing accepted",
			lc:       &fakeLifecycle{},
			wantErr:  "the controller returned no cluster",
			wantList: 0,
		},
		{
			name:         "list fails after an accepted create",
			lc:           &fakeLifecycle{created: created, listErr: errors.New("connection reset")},
			wantAccepted: created,
			wantErr:      "listing created cluster e2e-nico-forge-1 by name: connection reset",
			wantList:     1,
		},
		{
			name:         "list returns another cluster with the same name",
			lc:           &fakeLifecycle{created: created, listed: other},
			wantAccepted: created,
			wantErr:      "returned " + other.ID.String() + ", want " + created.ID.String(),
			wantList:     1,
		},
		{
			name:         "list returns no cluster",
			lc:           &fakeLifecycle{created: created},
			wantAccepted: created,
			wantErr:      "returned nil, want " + created.ID.String(),
			wantList:     1,
		},
		{
			name:         "create and list agree",
			lc:           &fakeLifecycle{created: created, listed: created},
			wantAccepted: created,
			wantList:     1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			accepted, err := createListedCluster(t.Context(), tt.lc, nvke.ClusterSpec{Name: "e2e"})
			require.Same(t, tt.wantAccepted, accepted)
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}
			require.Equal(t, tt.wantList, tt.lc.listCalls)
		})
	}
}

// The AfterAll cleanup deletes an accepted cluster that never became ready,
// and otherwise behaves as it did with only the ready cluster to go on.
func TestUnit_PlanTenantCleanup(t *testing.T) {
	ready := testCluster("ready")
	accepted := testCluster("accepted")

	tests := []struct {
		name           string
		ready          *api.Cluster
		accepted       *api.Cluster
		deleted        bool
		keep           bool
		deleteAccepted bool
		wantTarget     *api.Cluster
		wantCleanup    tenantCleanup
	}{
		{
			name:        "nothing created",
			wantCleanup: tenantCleanupNone,
		},
		{
			name:        "ready cluster not yet deleted",
			ready:       ready,
			accepted:    ready,
			wantTarget:  ready,
			wantCleanup: tenantCleanupDelete,
		},
		{
			name:        "ready cluster already deleted",
			ready:       ready,
			accepted:    ready,
			deleted:     true,
			wantCleanup: tenantCleanupNone,
		},
		{
			name:        "accepted, then the list or readiness check failed",
			accepted:    accepted,
			wantTarget:  accepted,
			wantCleanup: tenantCleanupDelete,
		},
		{
			name:        "accepted and not ready, lifecycle keeps it",
			accepted:    accepted,
			keep:        true,
			wantTarget:  accepted,
			wantCleanup: tenantCleanupKeep,
		},
		{
			name:           "accepted and not ready, delete taken but the wait expired",
			accepted:       accepted,
			deleteAccepted: true,
			wantTarget:     accepted,
			wantCleanup:    tenantCleanupLeaveToSweep,
		},
		{
			name:           "ready, delete taken but the wait expired",
			ready:          ready,
			accepted:       ready,
			deleteAccepted: true,
			wantTarget:     ready,
			wantCleanup:    tenantCleanupLeaveToSweep,
		},
		{
			name:        "ready cluster wins over the accepted record",
			ready:       ready,
			accepted:    accepted,
			wantTarget:  ready,
			wantCleanup: tenantCleanupDelete,
		},
		{
			name:        "reused cluster is kept",
			ready:       ready,
			keep:        true,
			wantTarget:  ready,
			wantCleanup: tenantCleanupKeep,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target, cleanup := planTenantCleanup(tt.ready, tt.accepted, tt.deleted, tt.keep, tt.deleteAccepted)
			require.Equal(t, tt.wantCleanup, cleanup)
			require.Same(t, tt.wantTarget, target)
		})
	}
}
