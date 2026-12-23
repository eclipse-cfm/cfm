//  Copyright (c) 2026 Metaform Systems, Inc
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
	"encoding/json"
	"testing"

	"github.com/eclipse-cfm/cfm/common/query/querytest"
	"github.com/stretchr/testify/require"
)

func TestPostgresEntityStore_QueryTests(t *testing.T) {
	querytest.Run(t, func(t *testing.T) querytest.Environment {
		_, err := testDB.Exec(`
			CREATE TABLE query_entities (
				id VARCHAR(255) PRIMARY KEY,
				version BIGINT NOT NULL,
				display_name TEXT,
				category VARCHAR(255),
				size BIGINT,
				active BOOLEAN,
				labels JSONB,
				parts JSONB,
				tags JSONB,
				role_map JSONB
			)`)
		require.NoError(t, err)
		t.Cleanup(func() { CleanupTestData(t, testDB) })

		builder := NewPostgresJSONBBuilder().
			WithFieldMappings(map[string]string{
				"displayName": "display_name",
				"kind":        "category",
				"roles":       "role_map",
			}).
			WithJSONBFieldTypes(map[string]JSONBFieldType{
				"labels": JSONBFieldTypeScalar,
				"parts":  JSONBFieldTypeArrayOfObjects,
				"tags":   JSONBFieldTypeArrayOfScalars,
				"roles":  JSONBFieldTypeMapOfArrays,
			})
		columns := []string{"id", "version", "display_name", "category", "size", "active", "labels", "parts", "tags", "role_map"}
		return querytest.Environment{
			Store:      NewPostgresEntityStore("query_entities", columns, recordToQueryEntity, queryEntityToRecord, builder),
			TrxContext: NewDBTransactionContext(testDB),
		}
	})
}

func queryEntityToRecord(entity *querytest.Entity) (*DatabaseRecord, error) {
	record := &DatabaseRecord{Values: map[string]any{
		"id":           entity.ID,
		"version":      entity.Version,
		"display_name": entity.DisplayName,
		"category":     entity.Category,
		"size":         entity.Size,
		"active":       entity.Active,
	}}
	for column, value := range map[string]any{
		"labels":   entity.Labels,
		"parts":    entity.Parts,
		"tags":     entity.Tags,
		"role_map": entity.Roles,
	} {
		document, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		record.Values[column] = document
	}
	return record, nil
}

// recordToQueryEntity only reads the ID, which is all that the tests compare
func recordToQueryEntity(_ *sql.Tx, record *DatabaseRecord) (*querytest.Entity, error) {
	return &querytest.Entity{ID: record.Values["id"].(string)}, nil
}
