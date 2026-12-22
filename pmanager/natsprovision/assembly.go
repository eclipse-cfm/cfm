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

package natsprovision

import (
	"context"
	"fmt"

	"github.com/eclipse-cfm/cfm/common/health"
	"github.com/eclipse-cfm/cfm/common/natsclient"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/nats-io/nats.go/jetstream"
)

type natsProvisionServiceAssembly struct {
	streamName       string
	natsClient       *natsclient.NatsClient
	provisionHandler *natsProvisionHandler
	system.DefaultServiceAssembly
	processCancel context.CancelFunc
}

func NewProvisionServiceAssembly(streamName string) system.ServiceAssembly {
	return &natsProvisionServiceAssembly{
		streamName: streamName,
	}
}

func (a *natsProvisionServiceAssembly) Name() string {
	return "NATs Provision"
}

func (a *natsProvisionServiceAssembly) Requires() []system.ServiceType {
	return []system.ServiceType{api.ProvisionManagerKey, natsclient.NatsClientKey}
}

func (a *natsProvisionServiceAssembly) Init(ctx *system.InitContext) error {

	a.natsClient = ctx.Registry.Resolve(natsclient.NatsClientKey).(*natsclient.NatsClient)

	natsContext := context.Background()
	defer natsContext.Done()

	provisionManager := ctx.Registry.Resolve(api.ProvisionManagerKey).(api.ProvisionManager)
	client := natsclient.NewMsgClient(a.natsClient)
	a.provisionHandler = newNatsProvisionHandler(client, provisionManager, ctx.LogMonitor)

	return nil
}

func (a *natsProvisionServiceAssembly) Start(startCtx *system.StartContext) error {
	var ctx context.Context

	consumer, err := a.setupConsumer(context.Background())
	if err != nil {
		return err
	}
	a.provisionHandler.Loop.Recreate = a.setupConsumer

	health.RegisterOptional(startCtx.Registry, func(r *health.Registry) {
		r.AddConsumerLoop("consumer:"+natsclient.CFMOrchestrationConsumer, &a.provisionHandler.Loop)
	})

	ctx, a.processCancel = context.WithCancel(context.Background())
	return a.provisionHandler.Init(ctx, consumer)
}

// setupConsumer sets up the consumer of the orchestration manifests of every namespace
func (a *natsProvisionServiceAssembly) setupConsumer(ctx context.Context) (jetstream.Consumer, error) {
	stream, err := natsclient.SetupStream(ctx, a.natsClient, a.streamName)
	if err != nil {
		return nil, fmt.Errorf("error initializing NATS stream: %w", err)
	}

	consumer, err := natsclient.SetupOrchestrationConsumer(ctx, stream)
	if err != nil {
		return nil, fmt.Errorf("error initializing NATS orchestration manifest consumer: %w", err)
	}
	return consumer, nil
}

// Finalize stops fetching manifests and waits for the manifest that is being handled.
func (a *natsProvisionServiceAssembly) Finalize() error {
	if a.provisionHandler == nil {
		return nil
	}
	return a.provisionHandler.Loop.Stop(natsclient.DefaultStopTimeout)
}

// Shutdown cancels a handler that did not finish in time. The NATS connection is closed by the assembly that provides it.
func (a *natsProvisionServiceAssembly) Shutdown() error {
	if a.processCancel != nil {
		a.processCancel()
	}
	return nil
}
