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

package natsagent

import (
	"context"
	"fmt"
	"time"

	"github.com/eclipse-cfm/cfm/common/health"
	"github.com/eclipse-cfm/cfm/common/natsclient"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/eclipse-cfm/cfm/pmanager/natsorchestration"
)

const (
	timeout = 10 * time.Second
)

// agentServiceAssembly provides common functionality for NATS-based agents
type agentServiceAssembly struct {
	agentName string
	// namespace is the namespace of the activities the agent executes
	namespace        string
	activityType     string
	clientConfig     natsclient.ClientConfig
	streamName       string
	assemblyProvider func() []system.ServiceAssembly
	newProcessor     func(ctx *AgentContext) api.ActivityProcessor
	requires         []system.ServiceType
	system.DefaultServiceAssembly

	natsClient *natsclient.NatsClient
	cancel     context.CancelFunc
	loop       *natsclient.FetchLoop
}

func (a *agentServiceAssembly) Name() string {
	return a.agentName
}

func (h *agentServiceAssembly) Requires() []system.ServiceType {
	return h.requires
}

func (a *agentServiceAssembly) Start(startCtx *system.StartContext) error {
	var err error
	a.natsClient, err = natsclient.NewNatsClient(a.clientConfig)
	if err != nil {
		return fmt.Errorf("failed to create NATS client: %w", err)
	}

	if err = a.setupConsumer(a.natsClient); err != nil {
		return fmt.Errorf("failed to create setup agent consumer: %w", err)
	}

	actx := &AgentContext{
		Monitor:  startCtx.LogMonitor,
		Registry: startCtx.Registry,
		Config:   startCtx.Config,
	}

	executor := &natsorchestration.NatsActivityExecutor{
		Client:            natsclient.NewMsgClient(a.natsClient),
		StreamName:        a.streamName,
		Namespace:         a.namespace,
		ActivityType:      a.activityType,
		ActivityProcessor: a.newProcessor(actx),
		Monitor:           startCtx.LogMonitor,
	}

	health.RegisterOptional(startCtx.Registry, func(r *health.Registry) {
		r.AddReadiness("nats", health.NatsConnectionCheck(a.natsClient.Connection))
		r.AddConsumerLoop("consumer:"+natsclient.ConsumerName(a.namespace, a.activityType), &executor.Loop)
	})

	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.loop = &executor.Loop

	return executor.Execute(ctx)
}

// Finalize stops fetching messages and waits for the message that is being handled.
func (a *agentServiceAssembly) Finalize() error {
	if a.loop == nil {
		return nil
	}
	return a.loop.Stop(natsclient.DefaultStopTimeout)
}

// Shutdown closes the connection before it cancels a handler that did not finish in time: a handler that fails because it
// was canceled can then no longer acknowledge its message, so the message is redelivered.
func (a *agentServiceAssembly) Shutdown() error {
	if a.natsClient != nil {
		a.natsClient.Connection.Close()
	}

	if a.cancel != nil {
		a.cancel()
	}
	return nil
}

func (a *agentServiceAssembly) setupConsumer(natsClient *natsclient.NatsClient) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	stream, err := natsclient.SetupStream(ctx, natsClient, a.streamName)

	if err != nil {
		return fmt.Errorf("error setting up agent stream: %w", err)
	}

	_, err = natsclient.SetupActivityConsumer(ctx, stream, a.namespace, a.activityType)

	if err != nil {
		return fmt.Errorf("error setting up agent consumer: %w", err)
	}

	return nil
}
