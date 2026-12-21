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

package memorystore

import (
	"testing"

	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/pmanager/core/definitiontest"
)

func TestMemoryDefinitionStore_DefinitionTests(t *testing.T) {
	definitiontest.Run(t, func(t *testing.T) definitiontest.Environment {
		return definitiontest.Environment{Store: NewDefinitionStore(), TrxContext: store.NoOpTransactionContext{}}
	})
}
