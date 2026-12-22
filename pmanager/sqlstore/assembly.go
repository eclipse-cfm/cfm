//  Copyright (c) 2025 Metaform Systems, Inc
//
//  This program and the accompanying materials are made available under the
//  terms of the Apache License, Version 2.0 which is available at
//  https://www.apache.org/licenses/LICENSE-2.0
//
//  SPDX-License-Identifier: Apache-2.0
//
//  Contributors:
//       Metaform Systems, Inc. - initial API and implementation
//

package sqlstore

import (
	"database/sql"
	"fmt"

	"github.com/XSAM/otelsql"
	"github.com/eclipse-cfm/cfm/common/health"
	"github.com/eclipse-cfm/cfm/common/sqlstore"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	_ "github.com/lib/pq" // Register PostgreSQL driver
)

const (
	driverName = "postgres"
	dsnKey     = "dsn"
)

type PostgresServiceAssembly struct {
	system.DefaultServiceAssembly
	db *sql.DB
}

func (a *PostgresServiceAssembly) Name() string {
	return "Provision Manager Postgres"
}

func (a *PostgresServiceAssembly) Provides() []system.ServiceType {
	return []system.ServiceType{api.DefinitionStoreKey, api.OrchestrationIndexKey, store.TransactionContextKey}
}

func (a *PostgresServiceAssembly) Requires() []system.ServiceType {
	return []system.ServiceType{}
}

func (a *PostgresServiceAssembly) Init(context *system.InitContext) error {
	context.Registry.Register(api.DefinitionStoreKey, newPostgresDefinitionStore())
	context.Registry.Register(api.OrchestrationIndexKey, newOrchestrationEntryStore())

	if !context.Config.IsSet(dsnKey) {
		return fmt.Errorf("missing Postgres DSN configuration: %s", dsnKey)
	}
	dsn := context.Config.GetString(dsnKey)
	pool, err := sqlstore.PoolFromConfig(context.Config)
	if err != nil {
		return fmt.Errorf("invalid database pool configuration: %w", err)
	}

	db, err := otelsql.Open(driverName, dsn)
	if err != nil {
		// The DSN carries the password, so it is not part of the error
		return fmt.Errorf("error opening database: %w", err)
	}
	pool.Apply(db)
	a.db = db

	txContext := sqlstore.NewDBTransactionContext(db)
	context.Registry.Register(store.TransactionContextKey, txContext)

	err = createTables(db)
	if err != nil {
		// Fail fast: without its tables the store cannot serve any request (every
		// query 500s). Returning the error aborts assembly, which panics the runtime
		// so the process exits non-zero and the orchestrator restarts it once the
		// database is reachable, rather than running permanently broken.
		return fmt.Errorf("failed to create tables: %w", err)
	}
	return nil
}

// Prepare contributes a readiness check that pings the database.
func (a *PostgresServiceAssembly) Prepare(ictx *system.InitContext) error {
	health.RegisterOptional(ictx.Registry, func(r *health.Registry) {
		r.AddReadiness("postgres", health.DatabaseCheck(a.db))
	})
	return nil
}

// Shutdown closes the database. It is not closed in Finalize, since requests and messages that are still being handled then
// use it.
func (a *PostgresServiceAssembly) Shutdown() error {
	if a.db == nil {
		return nil
	}
	return a.db.Close()
}

func createTables(db *sql.DB) error {
	return sqlstore.CreateSchema(db, createTablesWith)
}

func createTablesWith(db sqlstore.Executor) error {
	err := createActivityDefinitionsTable(db)
	if err != nil {
		return err
	}

	err = createOrchestrationDefinitionsTable(db)

	if err != nil {
		return err
	}

	err = createOrchestrationEntriesTable(db)

	if err != nil {
		return err
	}

	return nil
}
