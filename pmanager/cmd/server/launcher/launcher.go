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
	"fmt"
	"strconv"

	cfmauth "github.com/eclipse-cfm/cfm/assembly/auth"
	"github.com/eclipse-cfm/cfm/assembly/health"
	"github.com/eclipse-cfm/cfm/assembly/routing"
	"github.com/eclipse-cfm/cfm/common/natsclient"
	"github.com/eclipse-cfm/cfm/common/runtime"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/pmanager/core"
	"github.com/eclipse-cfm/cfm/pmanager/handler"
	"github.com/eclipse-cfm/cfm/pmanager/memorystore"
	"github.com/eclipse-cfm/cfm/pmanager/natsorchestration"
	"github.com/eclipse-cfm/cfm/pmanager/natsprovision"
	"github.com/eclipse-cfm/cfm/pmanager/sqlstore"
	"github.com/spf13/viper"
)

const (
	logPrefix    = "pmanager"
	defaultPort  = 8181
	configPrefix = "pm"
	httpKey      = "httpPort"
	postgresKey  = "postgres"
	uriKey       = "uri"
	bucketKey    = "bucket"
	streamKey    = "stream"
)

func LaunchAndWaitSignal() {
	Launch(runtime.CreateSignalShutdownChan())
}

func Launch(shutdown <-chan struct{}) {
	mode := runtime.LoadMode()

	logMonitor := runtime.LoadLogMonitor(logPrefix, mode)
	//goland:noinspection GoUnhandledErrorResult
	defer logMonitor.Sync()

	vConfig := system.LoadConfigOrPanic(configPrefix)
	vConfig.SetDefault(httpKey, defaultPort)

	uri := vConfig.GetString(uriKey)
	bucketValue := vConfig.GetString(bucketKey)
	streamValue := vConfig.GetString(streamKey)

	err := runtime.CheckRequiredParams(
		fmt.Sprintf("%s.%s", configPrefix, uriKey), uri,
		fmt.Sprintf("%s.%s", configPrefix, bucketKey), bucketValue,
		fmt.Sprintf("%s.%s", configPrefix, streamKey), streamValue)
	if err != nil {
		panic(fmt.Errorf("error launching Provision Manager: %w", err))
	}

	natsAuth, err := natsclient.AuthFromConfig(vConfig, mode)
	if err != nil {
		panic(fmt.Errorf("error launching Provision Manager: %w", err))
	}

	jetStreamConfig, err := natsclient.JetStreamFromConfig(vConfig)
	if err != nil {
		panic(fmt.Errorf("error launching Provision Manager: %w", err))
	}

	postgres, err := postgresEnabled(vConfig)
	if err != nil {
		panic(fmt.Errorf("error launching Provision Manager: %w", err))
	}

	assembler := system.NewServiceAssembler(logMonitor, vConfig, mode)

	assembler.Register(&routing.RouterServiceAssembly{})
	assembler.Register(&health.HealthServiceAssembly{})
	assembler.Register(&cfmauth.AuthServiceAssembly{})
	assembler.Register(&handler.HandlerServiceAssembly{})

	if postgres {
		assembler.Register(&sqlstore.PostgresServiceAssembly{})
	} else {
		assembler.Register(&store.NoOpTrxAssembly{})
		assembler.Register(&memorystore.MemoryStoreServiceAssembly{})
	}

	assembler.Register(natsorchestration.NewOrchestratorServiceAssembly(natsclient.ClientConfig{URL: uri, Bucket: bucketValue, Auth: natsAuth, TLS: natsclient.TLSFromConfig(vConfig), InboxPrefix: vConfig.GetString(natsclient.InboxPrefixKey), Resources: jetStreamConfig}, streamValue))
	assembler.Register(natsprovision.NewProvisionServiceAssembly(streamValue))
	assembler.Register(&core.PMCoreServiceAssembly{})

	if err := runtime.SetupTelemetry("cfm.pmanager", shutdown); err != nil {
		logMonitor.Warnf("Error setting up telemetry: %s. Traces and metrics will not be available.", err.Error())
	}
	runtime.AssembleAndLaunch(assembler, "Provision Manager", logMonitor, shutdown)
}

// postgresEnabled returns whether definitions and the orchestration index are stored in Postgres. A value that is not a
// boolean is an error, since falling back to the in-memory store would lose data on restart.
func postgresEnabled(config *viper.Viper) (bool, error) {
	if !config.IsSet(postgresKey) {
		return false, nil
	}
	value := config.GetString(postgresKey)
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("invalid value %q for %s.%s: must be true or false", value, configPrefix, postgresKey)
	}
	return enabled, nil
}
