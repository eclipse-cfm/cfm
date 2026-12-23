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
	"testing"

	"github.com/eclipse-cfm/cfm/common/sqlstore"
	"github.com/eclipse-cfm/cfm/pmanager/core/orchestrationtest"
)

func TestPostgresOrchestrationEntryStore_QueryTests(t *testing.T) {
	orchestrationtest.RunQueryTests(t, func(t *testing.T) orchestrationtest.Environment {
		setupOrchestrationEntryTable(t, testDB)
		t.Cleanup(func() { cleanupOrchestrationEntryTestData(t, testDB) })
		return orchestrationtest.Environment{
			Store:      newOrchestrationEntryStore(),
			TrxContext: sqlstore.NewDBTransactionContext(testDB),
		}
	})
}
