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

	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// warnRecorder records the messages logged with Warnf.
type warnRecorder struct {
	system.NoopMonitor
	warnings []string
}

func (w *warnRecorder) Warnf(message string, _ ...any) {
	w.warnings = append(w.warnings, message)
}

func TestInit_WarnsInProductionMode(t *testing.T) {
	tests := []struct {
		mode     system.RuntimeMode
		warnings int
	}{
		{mode: system.ProductionMode, warnings: 1},
		{mode: system.DevelopmentMode, warnings: 0},
		{mode: system.DebugMode, warnings: 0},
	}

	for _, tt := range tests {
		t.Run(string(tt.mode), func(t *testing.T) {
			monitor := &warnRecorder{}
			ctx := &system.InitContext{
				StartContext: system.StartContext{
					Registry:   system.NewServiceRegistry(),
					LogMonitor: monitor,
					Config:     viper.New(),
					Mode:       tt.mode,
				},
			}

			require.NoError(t, MemoryStoreServiceAssembly{}.Init(ctx))

			require.Len(t, monitor.warnings, tt.warnings)
			if tt.warnings > 0 {
				assert.Contains(t, monitor.warnings[0], "lost on restart")
			}
			assert.NotNil(t, ctx.Registry.Resolve(api.DefinitionStoreKey))
			assert.NotNil(t, ctx.Registry.Resolve(api.OrchestrationIndexKey))
		})
	}
}
