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
	"fmt"

	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/sqlstore"
)

const (
	cfmOrchestrationEntriesTable     = "orchestration_entries"
	cfmOrchestrationDefinitionsTable = "orchestration_definitions"
	cfmActivityDefinitionsTable      = "activity_definitions"
)

// Note fields are quoted to avoid some IDEs (Goland) reformatting them to uppercase

// createOrchestrationEntriesTable creates the table of the orchestration index. The id column holds the orchestration
// key, see api.OrchestrationKey. Its length is api.MaxOrchestrationKeyLength, and the length of the correlation_id
// column is model.MaxCorrelationIDLength: the Provision Manager only starts orchestrations that fit.
func createOrchestrationEntriesTable(db sqlstore.Executor) error {
	_, err := db.Exec(fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS %[1]s (
			id VARCHAR(255) PRIMARY KEY,
			namespace VARCHAR(255) NOT NULL DEFAULT '%[2]s',
			version BIGINT NOT NULL,
			correlation_id VARCHAR(255) NOT NULL ,
		    definition_id VARCHAR(255) NOT NULL,
			"state" INTEGER,
			state_timestamp TIMESTAMP NOT NULL ,
			created_timestamp TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			orchestration_type VARCHAR(255)
		);
		-- entries created before namespaces were introduced belong to the default namespace
		ALTER TABLE %[1]s ADD COLUMN IF NOT EXISTS namespace VARCHAR(255) NOT NULL DEFAULT '%[2]s';
		CREATE INDEX IF NOT EXISTS idx_orchestration_entries_namespace ON %[1]s(namespace);
		-- the KV revision of the update that wrote the entry; entries created before it was recorded have none (0)
		ALTER TABLE %[1]s ADD COLUMN IF NOT EXISTS revision BIGINT NOT NULL DEFAULT 0
	`, cfmOrchestrationEntriesTable, model.DefaultNamespace))
	if err != nil {
		return err
	}
	return migrateOrchestrationEntryKeys(db)
}

// migrateOrchestrationEntryKeys keys the orchestration entries by namespace and orchestration ID, see
// api.OrchestrationKey. The orchestration ID moves to its own column. The entries that were stored before have no
// orchestration ID yet, which marks them as not migrated, so the migration can run on every start.
func migrateOrchestrationEntryKeys(db sqlstore.Executor) error {
	_, err := db.Exec(fmt.Sprintf(`
		ALTER TABLE %[1]s ADD COLUMN IF NOT EXISTS orchestration_id VARCHAR(255);
		UPDATE %[1]s SET orchestration_id = id, id = namespace || '.' || id WHERE orchestration_id IS NULL;
		ALTER TABLE %[1]s ALTER COLUMN orchestration_id SET NOT NULL;
		CREATE INDEX IF NOT EXISTS idx_orchestration_entries_namespace_orchestration_id ON %[1]s(namespace, orchestration_id)
	`, cfmOrchestrationEntriesTable))
	if err != nil {
		return err
	}
	return createOrchestrationEntryQueryIndexes(db)
}

// createOrchestrationEntryQueryIndexes creates the indexes of the fields that queries commonly filter on. A query of a
// caller is always restricted to one namespace, so the namespace comes first. Only the clean-up of finished orchestrations
// queries all namespaces, by the state timestamp.
func createOrchestrationEntryQueryIndexes(db sqlstore.Executor) error {
	_, err := db.Exec(fmt.Sprintf(`
		CREATE INDEX IF NOT EXISTS idx_orchestration_entries_namespace_correlation_id ON %[1]s(namespace, correlation_id);
		CREATE INDEX IF NOT EXISTS idx_orchestration_entries_namespace_definition_id ON %[1]s(namespace, definition_id);
		CREATE INDEX IF NOT EXISTS idx_orchestration_entries_namespace_state ON %[1]s(namespace, "state");
		CREATE INDEX IF NOT EXISTS idx_orchestration_entries_state_timestamp ON %[1]s(state_timestamp)
	`, cfmOrchestrationEntriesTable))
	return err
}

func createOrchestrationDefinitionsTable(db sqlstore.Executor) error {
	_, err := db.Exec(fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS %[1]s (
		    id VARCHAR(255) PRIMARY KEY,
			namespace VARCHAR(255) NOT NULL DEFAULT '%[2]s',
			"type" VARCHAR(255),
			version BIGINT NOT NULL,
			description TEXT,
			active BOOLEAN DEFAULT FALSE,
			"schema" JSONB,
			activities JSONB,
		    templateref TEXT,
			compensation_type VARCHAR(255)
		);
		CREATE INDEX IF NOT EXISTS idx_orchestration_type ON %[1]s(TYPE)
	`, cfmOrchestrationDefinitionsTable, model.DefaultNamespace))
	if err != nil {
		return err
	}
	return migrateDefinitionKeys(db, cfmOrchestrationDefinitionsTable)
}

func createActivityDefinitionsTable(db sqlstore.Executor) error {
	_, err := db.Exec(fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS %[1]s (
		    id VARCHAR(255) PRIMARY KEY,
			namespace VARCHAR(255) NOT NULL DEFAULT '%[2]s',
			"type" VARCHAR(255),
			version BIGINT NOT NULL,
			description TEXT,
			input_schema JSONB,
			output_schema JSONB
		)
	`, cfmActivityDefinitionsTable, model.DefaultNamespace))
	if err != nil {
		return err
	}
	return migrateDefinitionKeys(db, cfmActivityDefinitionsTable)
}

// migrateDefinitionKeys moves the definitions that were stored before namespaces were introduced into the default
// namespace. Their key was the type alone, and is changed to the key of the type in the default namespace, see
// api.DefinitionKey. A type cannot contain the key separator, so a key without it was not migrated yet, and the
// migration can run on every start.
func migrateDefinitionKeys(db sqlstore.Executor, table string) error {
	_, err := db.Exec(fmt.Sprintf(`
		ALTER TABLE %[1]s ADD COLUMN IF NOT EXISTS namespace VARCHAR(255) NOT NULL DEFAULT '%[2]s';
		UPDATE %[1]s SET id = namespace || '/' || "type" WHERE POSITION('/' IN id) = 0;
		CREATE INDEX IF NOT EXISTS idx_%[1]s_namespace_type ON %[1]s(namespace, "type")
	`, table, model.DefaultNamespace))
	return err
}
