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

package launcher

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/eclipse-cfm/cfm/common/fixtures"
	"github.com/eclipse-cfm/cfm/common/natsfixtures"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

const (
	testTimeout = 30 * time.Second
	streamName  = "cfm-orchestration"
)

func TestTestAgent_Integration(t *testing.T) {
	fixtures.IsolateConfig(t)

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	// Set up NATS container
	nt, err := natsfixtures.SetupNatsContainer(ctx, "test-orchestration-bucket")

	require.NoError(t, err)

	defer natsfixtures.TeardownNatsContainer(ctx, nt)

	natsfixtures.SetupTestStream(t, ctx, nt.Client, streamName)

	// Required agent config
	t.Setenv("PM_URI", nt.URI)
	t.Setenv("PM_NATS_AUTH_ALLOWANONYMOUS", "true")
	t.Setenv("PM_BUCKET", "cfm-bucket")
	t.Setenv("PM_STREAM", streamName)
	t.Setenv("PM_HTTPPORT", strconv.Itoa(fixtures.GetRandomPort(t)))
	t.Setenv("PM_AUTH_ENABLED", "false")
	t.Setenv("PM_AUTH_ALLOWDISABLED", "true")

	// Create and start the test agent
	shutdownChannel := make(chan struct{})
	go func() {
		Launch(shutdownChannel)
	}()

	// shut agent down
	shutdownChannel <- struct{}{}
}

// An instance whose port is in use exits. Before, it kept running and consuming messages without serving its API.
func TestLaunch_FailsWhenPortIsInUse(t *testing.T) {
	fixtures.IsolateConfig(t)

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	nt, err := natsfixtures.SetupNatsContainer(ctx, "test-orchestration-bucket")
	require.NoError(t, err)
	defer natsfixtures.TeardownNatsContainer(ctx, nt)

	listener, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	defer listener.Close()

	t.Setenv("PM_URI", nt.URI)
	t.Setenv("PM_NATS_AUTH_ALLOWANONYMOUS", "true")
	t.Setenv("PM_BUCKET", "cfm-bucket")
	t.Setenv("PM_STREAM", streamName)
	t.Setenv("PM_HTTPPORT", strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
	t.Setenv("PM_AUTH_ENABLED", "false")
	t.Setenv("PM_AUTH_ALLOWDISABLED", "true")

	launched := make(chan any, 1)
	go func() {
		defer func() { launched <- recover() }()
		Launch(make(chan struct{}))
	}()

	select {
	case failure := <-launched:
		launchErr, ok := failure.(error)
		require.True(t, ok, "Launch must panic with an error, got %v", failure)
		require.ErrorContains(t, launchErr, "failed to open the port of the HTTP server")
	case <-ctx.Done():
		t.Fatal("the Provision Manager kept running without a listener")
	}
}

func TestPostgresEnabled(t *testing.T) {
	tests := []struct {
		name    string
		value   string // an empty environment variable counts as not set
		enabled bool
		wantErr bool
	}{
		{name: "not set", value: "", enabled: false},
		{name: "true", value: "true", enabled: true},
		{name: "one", value: "1", enabled: true},
		{name: "false", value: "false", enabled: false},
		{name: "zero", value: "0", enabled: false},
		{name: "not a boolean", value: "yes", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixtures.IsolateConfig(t)
			t.Setenv("PM_POSTGRES", tt.value)

			enabled, err := postgresEnabled(system.LoadConfigOrPanic(configPrefix))

			if tt.wantErr {
				require.ErrorContains(t, err, "pm.postgres")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.enabled, enabled)
		})
	}
}

func TestPostgresEnabled_ConfigFileBoolean(t *testing.T) {
	for _, value := range []bool{true, false} {
		config := viper.New()
		config.Set(postgresKey, value)

		enabled, err := postgresEnabled(config)

		require.NoError(t, err)
		require.Equal(t, value, enabled)
	}
}
