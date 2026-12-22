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

package system

import (
	"errors"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServiceAssembler(t *testing.T) {
	t.Run("Register", func(t *testing.T) {
		logMonitor := NoopMonitor{}
		assembler := NewServiceAssembler(logMonitor, viper.New(), DebugMode)
		mock := &MockServiceAssembly{name: "Test Assembly"}

		assembler.Register(mock)

		assert.Len(t, assembler.assemblies, 1)
		assert.Equal(t, mock, assembler.assemblies[0])
	})

	t.Run("Assemble", func(t *testing.T) {
		t.Run("Simple", func(t *testing.T) {
			logMonitor := NoopMonitor{}
			assembler := NewServiceAssembler(logMonitor, viper.New(), DebugMode)
			mock := &MockServiceAssembly{
				name:     "Test Assembly",
				provides: []ServiceType{"service1"},
			}

			assembler.Register(mock)

			err := assembler.Assemble()
			assert.NoError(t, err)
		})

		t.Run("WithDependencies", func(t *testing.T) {
			logMonitor := NoopMonitor{}
			assembler := NewServiceAssembler(logMonitor, viper.New(), DebugMode)

			mock1 := &MockServiceAssembly{
				name:     "Test Assembly 1",
				provides: []ServiceType{"service1"},
			}

			mock2 := &MockServiceAssembly{
				name:     "Test Assembly 2",
				provides: []ServiceType{"service2"},
				requires: []ServiceType{"service1"},
			}

			assembler.Register(mock2)
			assembler.Register(mock1)

			err := assembler.Assemble()
			assert.NoError(t, err)
		})

		t.Run("MissingDependency", func(t *testing.T) {
			logMonitor := NoopMonitor{}
			assembler := NewServiceAssembler(logMonitor, viper.New(), DebugMode)

			mock := &MockServiceAssembly{
				name:     "Test Assembly",
				requires: []ServiceType{"missing-service"},
			}

			assembler.Register(mock)

			err := assembler.Assemble()
			assert.Error(t, err)
		})

		t.Run("CyclicDependency", func(t *testing.T) {
			logMonitor := NoopMonitor{}
			assembler := NewServiceAssembler(logMonitor, viper.New(), DebugMode)

			mock1 := &MockServiceAssembly{
				name:     "Test Assembly 1",
				provides: []ServiceType{"service1"},
				requires: []ServiceType{"service2"},
			}

			mock2 := &MockServiceAssembly{
				name:     "Test Assembly 2",
				provides: []ServiceType{"service2"},
				requires: []ServiceType{"service1"},
			}

			assembler.Register(mock1)
			assembler.Register(mock2)

			err := assembler.Assemble()
			assert.Error(t, err)
		})

		t.Run("InitializationError", func(t *testing.T) {
			logMonitor := NoopMonitor{}
			assembler := NewServiceAssembler(logMonitor, viper.New(), DebugMode)

			expectedError := errors.New("initialization failed")
			mock := &MockServiceAssembly{
				name:     "Test Assembly",
				provides: []ServiceType{"service1"},
				initFunc: func(*ServiceRegistry) error {
					return expectedError
				},
			}

			assembler.Register(mock)

			err := assembler.Assemble()
			assert.Error(t, err)
		})
	})

	t.Run("LifecycleMethods", func(t *testing.T) {
		logMonitor := NoopMonitor{}
		assembler := NewServiceAssembler(logMonitor, viper.New(), DebugMode)

		preparedCh := make(chan bool, 1)
		startedCh := make(chan bool, 1)
		shutdownCh := make(chan bool, 1)

		mock := &MockServiceAssembly{
			name:     "Test Assembly",
			provides: []ServiceType{"service1"},
			prepareFunc: func() error {
				preparedCh <- true
				return nil
			},
			startFunc: func() error {
				startedCh <- true
				return nil
			},
			shutdownFunc: func() error {
				shutdownCh <- true
				return nil
			},
		}

		assembler.Register(mock)

		err := assembler.Assemble()
		require.NoError(t, err)

		select {
		case <-preparedCh:
			// Success
		case <-time.After(time.Second):
			assert.Fail(t, "Prepare method was not called")
		}

		select {
		case <-startedCh:
			// Success
		case <-time.After(time.Second):
			assert.Fail(t, "Start method was not called")
		}

		err = assembler.Shutdown()
		require.NoError(t, err)

		select {
		case <-shutdownCh:
			// Success
		case <-time.After(time.Second):
			assert.Fail(t, "Shutdown method was not called")
		}
	})
}

// Every assembly is finalized before the first one is shut down, dependents before the assemblies they require.
func TestServiceAssembler_ShutdownOrder(t *testing.T) {
	var events []string
	record := func(event string) func() error {
		return func() error {
			events = append(events, event)
			return nil
		}
	}
	newMock := func(name string, provides []ServiceType, requires []ServiceType) *MockServiceAssembly {
		return &MockServiceAssembly{
			name:         name,
			provides:     provides,
			requires:     requires,
			startFunc:    record("start " + name),
			finalizeFunc: record("finalize " + name),
			shutdownFunc: record("shutdown " + name),
		}
	}
	assembler := NewServiceAssembler(NoopMonitor{}, viper.New(), DebugMode)
	assembler.Register(newMock("consumer", nil, []ServiceType{"nats"}))
	assembler.Register(newMock("database", []ServiceType{"database"}, nil))
	assembler.Register(newMock("nats", []ServiceType{"nats"}, []ServiceType{"database"}))

	require.NoError(t, assembler.Assemble())
	require.NoError(t, assembler.Shutdown())

	assert.Equal(t, []string{
		"start database", "start nats", "start consumer",
		"finalize consumer", "finalize nats", "finalize database",
		"shutdown consumer", "shutdown nats", "shutdown database",
	}, events)
}

func TestServiceAssembler_ShutdownContinuesAfterErrors(t *testing.T) {
	finalizeErr, shutdownErr := errors.New("finalize failed"), errors.New("shutdown failed")
	var stopped []string
	assembler := NewServiceAssembler(NoopMonitor{}, viper.New(), DebugMode)
	assembler.Register(&MockServiceAssembly{
		name:         "dependent",
		requires:     []ServiceType{"service"},
		finalizeFunc: func() error { return finalizeErr },
		shutdownFunc: func() error { return shutdownErr },
	})
	assembler.Register(&MockServiceAssembly{
		name:         "provider",
		provides:     []ServiceType{"service"},
		finalizeFunc: func() error { stopped = append(stopped, "finalize"); return nil },
		shutdownFunc: func() error { stopped = append(stopped, "shutdown"); return nil },
	})
	require.NoError(t, assembler.Assemble())

	err := assembler.Shutdown()

	require.ErrorIs(t, err, finalizeErr)
	require.ErrorIs(t, err, shutdownErr)
	assert.Equal(t, []string{"finalize", "shutdown"}, stopped, "the other assembly must still be stopped")
}

// contextCapturingAssembly keeps the context it was started with.
type contextCapturingAssembly struct {
	DefaultServiceAssembly
	ctx *StartContext
}

func (a *contextCapturingAssembly) Name() string { return "capturing" }

func (a *contextCapturingAssembly) Start(ctx *StartContext) error {
	a.ctx = ctx
	return nil
}

func TestServiceAssembler_Failures(t *testing.T) {
	assembly := &contextCapturingAssembly{}
	assembler := NewServiceAssembler(NoopMonitor{}, viper.New(), DebugMode)
	assembler.Register(assembly)
	require.NoError(t, assembler.Assemble())
	assert.Empty(t, assembler.Failures())

	first := errors.New("first")
	assembly.ctx.ReportFailure(first)
	assembly.ctx.ReportFailure(errors.New("second")) // must not block

	require.Len(t, assembler.Failures(), 1)
	assert.Equal(t, first, <-assembler.Failures())
}

func TestStartContext_ReportFailureWithoutAssembler(t *testing.T) {
	assert.NotPanics(t, func() { (&StartContext{}).ReportFailure(errors.New("failed")) })
}

// MockServiceAssembly implements ServiceAssembly interface for testing
type MockServiceAssembly struct {
	name         string
	provides     []ServiceType
	requires     []ServiceType
	initFunc     func(*ServiceRegistry) error
	prepareFunc  func() error
	startFunc    func() error
	finalizeFunc func() error
	shutdownFunc func() error
}

func (m *MockServiceAssembly) Name() string            { return m.name }
func (m *MockServiceAssembly) Provides() []ServiceType { return m.provides }
func (m *MockServiceAssembly) Requires() []ServiceType { return m.requires }
func (m *MockServiceAssembly) Init(ctx *InitContext) error {
	if m.initFunc != nil {
		return m.initFunc(ctx.Registry)
	}
	return nil
}
func (m *MockServiceAssembly) Finalize() error {
	if m.finalizeFunc != nil {
		return m.finalizeFunc()
	}
	return nil
}

func (m *MockServiceAssembly) Prepare(*InitContext) error {
	if m.prepareFunc != nil {
		return m.prepareFunc()
	}
	return nil
}

func (m *MockServiceAssembly) Start(*StartContext) error {
	if m.startFunc != nil {
		return m.startFunc()
	}
	return nil
}

func (m *MockServiceAssembly) Shutdown() error {
	if m.shutdownFunc != nil {
		return m.shutdownFunc()
	}
	return nil
}
