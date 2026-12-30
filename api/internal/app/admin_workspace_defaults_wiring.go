// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/api/internal/services"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	"github.com/lenaxia/llmsafespaces/api/internal/services/workspace"
)

// newAdminWorkspaceDefaultsHandler wires the admin apply-defaults action
// (settings audit S2 / F3) onto the production workspace service. The audit
// row shares the usage/admin-session *sql.DB handle; a non-*database.Service
// DB (tests) simply skips the audit row. A non-*workspace.Service (tests)
// leaves the route unmounted rather than mounting a handler that can only 503.
func newAdminWorkspaceDefaultsHandler(svc *services.Services, log *logger.Logger) *handlers.AdminWorkspaceDefaultsHandler {
	wsSvc, ok := svc.Workspace.(*workspace.Service)
	if !ok {
		return nil
	}
	if dbSvc, ok := svc.Database.(*database.Service); ok {
		return handlers.NewAdminWorkspaceDefaultsHandler(wsSvc, dbSvc.DB, log)
	}
	return handlers.NewAdminWorkspaceDefaultsHandler(wsSvc, nil, log)
}
