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

package e2etests

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-cfm/cfm/common/fixtures"
	"github.com/eclipse-cfm/cfm/common/lifecycleagent"
	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/natsclient"
	"github.com/eclipse-cfm/cfm/common/natsfixtures"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// leastPrivilegeConfig is the documented sample NATS authorization block. Running the tests below against it keeps the
// documentation in sync with the subjects the components actually use.
const leastPrivilegeConfig = "../../docs/developer/nats/least-privilege.conf"

// Test_VerifyLeastPrivilegeNatsUsers_KeyManagementEvents verifies that the documented permissions let IdentityHub
// deliver key pair events to the key management agent, and that no other component can publish them or start
// orchestrations.
func Test_VerifyLeastPrivilegeNatsUsers_KeyManagementEvents(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	// An unrestricted admin user stands in for the out-of-band provisioning of the event stream
	nt, err := natsfixtures.SetupNatsContainerWithConfig(ctx, cfmBucket, readLeastPrivilegeConfig(t, true), nil,
		natsclient.ClientConfig{Auth: natsclient.UserInfoAuth{Username: "admin", Password: "admin-secret"}})
	require.NoError(t, err)
	defer natsfixtures.TeardownNatsContainer(ctx, nt)

	const agentName = "keymanagement-agent"
	const eventStream = "cfm-events"
	_, err = nt.Client.JetStream.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:      eventStream,
		Retention: jetstream.InterestPolicy,
		Storage:   jetstream.MemoryStorage,
		Subjects:  []string{"events.keypair.>"},
	})
	require.NoError(t, err)

	fixtures.IsolateConfig(t)
	p := strings.ToUpper(strings.ReplaceAll(agentName, "-", ""))
	t.Setenv(p+"_URI", nt.URI)
	t.Setenv(p+"_BUCKET", cfmBucket)
	t.Setenv(p+"_STREAM", eventStream)
	t.Setenv(p+"_NATS_AUTH_METHOD", natsclient.AuthMethodUserInfo)
	t.Setenv(p+"_NATS_AUTH_USERNAME", agentName)
	t.Setenv(p+"_NATS_AUTH_PASSWORD", agentName+"-secret")
	t.Setenv(p+"_NATS_INBOXPREFIX", inboxPrefix(agentName))

	proc := &captureProcessor{received: make(chan lifecycleagent.EventContext[lifecycleagent.CloudEvent[itemCreated]], 1)}
	shutdown := make(chan struct{})
	go lifecycleagent.LaunchAgent(shutdown, lifecycleagent.LauncherConfig[lifecycleagent.CloudEvent[itemCreated]]{
		AgentName:    agentName,
		ServiceName:  "cfm.agent." + agentName,
		ConfigPrefix: strings.ToLower(p),
		Subjects:     []string{"events.keypair.>"},
		NewProcessor: func(*lifecycleagent.AgentContext) lifecycleagent.EventProcessor[lifecycleagent.CloudEvent[itemCreated]] {
			return proc
		},
	})
	defer close(shutdown)

	require.Eventually(t, func() bool {
		stream, err := nt.Client.JetStream.Stream(ctx, eventStream)
		if err != nil {
			return false
		}
		_, err = stream.Consumer(ctx, agentName)
		return err == nil
	}, testTimeout, eventsPoll, "agent durable consumer should be created")

	identityHub := connectAs(t, nt.URI, identityHubUser)
	_, err = identityHub.Publish(ctx, "events.keypair.activated",
		[]byte(`{"specversion":"1.0","id":"evt-1","source":"/identityhub","type":"keypair.activated","data":{"itemId":"42"}}`))
	require.NoError(t, err)

	select {
	case evt := <-proc.received:
		assert.Equal(t, "events.keypair.activated", evt.Subject)
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for the key pair event to be dispatched")
	}

	denied := []struct{ user, subject string }{
		{"identityhub", natsclient.CFMOrchestrationSubject},
		{"pmanager", natsclient.CFMOrchestrationSubject},
		{"test-activity-agent", natsclient.CFMOrchestrationSubject},
		{"keymanagement-agent", natsclient.CFMOrchestrationSubject},
		{"pmanager", "events.keypair.revoked"},
		{"tmanager", "events.keypair.revoked"},
		{"test-activity-agent", "events.keypair.revoked"},
		{"tmanager", natsclient.CFMOrchestrationResponseSubject},
		{"tmanager", "$KV." + cfmBucket + ".default.some-orchestration"},
		{"keymanagement-agent", "$KV." + cfmBucket + ".default.some-orchestration"},
	}
	for _, d := range denied {
		t.Run(fmt.Sprintf("%s cannot publish %s", d.user, d.subject), func(t *testing.T) {
			publishCtx, cancelPublish := context.WithTimeout(ctx, 2*time.Second)
			defer cancelPublish()
			_, err := connectAs(t, nt.URI, d.user).Publish(publishCtx, d.subject, []byte("{}"))
			assert.Error(t, err)
		})
	}
}

// Test_VerifyLeastPrivilegeNatsUsers_NamespacesAreSeparated verifies that the documented permissions keep the managers
// and agents of two namespaces that share the Provision Manager apart: neither can publish to the subjects of the other
// namespace, nor read or write its orchestration state, nor consume its activities, nor read the replies to the requests
// of another component.
func Test_VerifyLeastPrivilegeNatsUsers_NamespacesAreSeparated(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	// An unrestricted admin user stands in for the out-of-band provisioning of the stream and the orchestration state
	nt, err := natsfixtures.SetupNatsContainerWithConfig(ctx, cfmBucket, readLeastPrivilegeConfig(t, true), nil,
		natsclient.ClientConfig{Auth: natsclient.UserInfoAuth{Username: "admin", Password: "admin-secret"}})
	require.NoError(t, err)
	defer natsfixtures.TeardownNatsContainer(ctx, nt)

	stream, err := natsclient.SetupStream(ctx, nt.Client, streamName)
	require.NoError(t, err)
	for _, key := range []string{"default.orchestration-1", "second.orchestration-1"} {
		_, err = nt.Client.KVStore.Put(ctx, key, []byte("{}"))
		require.NoError(t, err)
	}

	publish := func(user string, subject string) error {
		publishCtx, cancelPublish := context.WithTimeout(ctx, 2*time.Second)
		defer cancelPublish()
		_, err := connectAs(t, nt.URI, user).Publish(publishCtx, subject, []byte("{}"))
		return err
	}
	readState := func(user string, key string) error {
		readCtx, cancelRead := context.WithTimeout(ctx, 2*time.Second)
		defer cancelRead()
		kv, err := connectAs(t, nt.URI, user).KeyValue(readCtx, cfmBucket)
		if err != nil {
			return err
		}
		_, err = kv.Get(readCtx, key)
		return err
	}

	allowed := []struct{ user, subject string }{
		{"second-manager", natsclient.Subject("second", natsclient.CFMOrchestration)},
		{"second-test-activity-agent", natsclient.Subject("second", "test-activity")},
		{"second-test-activity-agent", natsclient.ResponseSubject("second", "")},
		{"second-test-activity-agent", "$KV." + cfmBucket + ".second.orchestration-2"},
		{"pmanager", natsclient.Subject("second", "test-activity")},
		{"pmanager", natsclient.ResponseSubject("second", "")},
	}
	for _, a := range allowed {
		t.Run(fmt.Sprintf("%s can publish %s", a.user, a.subject), func(t *testing.T) {
			assert.NoError(t, publish(a.user, a.subject))
		})
	}

	denied := []struct{ user, subject string }{
		{"second-manager", natsclient.CFMOrchestrationSubject},
		{"second-manager", natsclient.Subject("second", "test-activity")},
		{"second-test-activity-agent", natsclient.Subject(model.DefaultNamespace, "test-activity")},
		{"second-test-activity-agent", natsclient.CFMOrchestrationResponseSubject},
		{"second-test-activity-agent", natsclient.Subject("second", natsclient.CFMOrchestration)},
		{"second-test-activity-agent", "$KV." + cfmBucket + ".default.orchestration-1"},
		{"test-activity-agent", natsclient.Subject("second", "test-activity")},
		{"test-activity-agent", natsclient.ResponseSubject("second", "")},
		{"test-activity-agent", "$KV." + cfmBucket + ".second.orchestration-1"},
		{"tmanager", natsclient.Subject("second", natsclient.CFMOrchestration)},
		{"pmanager", natsclient.Subject("second", natsclient.CFMOrchestration)},
	}
	for _, d := range denied {
		t.Run(fmt.Sprintf("%s cannot publish %s", d.user, d.subject), func(t *testing.T) {
			assert.Error(t, publish(d.user, d.subject))
		})
	}

	t.Run("an agent reads the orchestration state of its namespace only", func(t *testing.T) {
		assert.NoError(t, readState("second-test-activity-agent", "second.orchestration-1"))
		assert.Error(t, readState("second-test-activity-agent", "default.orchestration-1"))
		assert.NoError(t, readState("test-activity-agent", "default.orchestration-1"))
		assert.Error(t, readState("test-activity-agent", "second.orchestration-1"))
	})

	t.Run("an agent consumes the activities of its namespace only", func(t *testing.T) {
		agentStream, err := connectAs(t, nt.URI, "second-test-activity-agent").Stream(ctx, stream.CachedInfo().Config.Name)
		require.NoError(t, err)
		_, err = natsclient.SetupActivityConsumer(ctx, agentStream, "second", "test-activity")
		assert.NoError(t, err)

		consumerCtx, cancelConsumer := context.WithTimeout(ctx, 2*time.Second)
		defer cancelConsumer()
		_, err = natsclient.SetupActivityConsumer(consumerCtx, agentStream, model.DefaultNamespace, "test-activity")
		assert.Error(t, err)
	})

	// subscribe returns the permission error of the server, or nil when the user may subscribe to the subject
	subscribe := func(user string, subject string) error {
		connection, err := nats.Connect(nt.URI, nats.UserInfo(user, user+"-secret"), nats.PermissionErrOnSubscribe(true))
		require.NoError(t, err)
		defer connection.Close()
		subscription, err := connection.SubscribeSync(subject)
		require.NoError(t, err)
		// the server has processed the subscription, and reported a violation, once the flush returns
		require.NoError(t, connection.Flush())
		_, err = subscription.NextMsg(100 * time.Millisecond)
		if errors.Is(err, nats.ErrTimeout) {
			return nil
		}
		return err
	}

	t.Run("a component subscribes to its own inbox only", func(t *testing.T) {
		users := []string{"tmanager", "pmanager", "test-activity-agent", "second-manager", "second-test-activity-agent", "keymanagement-agent"}
		for _, user := range users {
			assert.NoError(t, subscribe(user, inboxPrefix(user)+".>"), "%s should subscribe to its own inbox", user)
			// the default inbox of NATS clients, which IdentityHub uses
			assert.ErrorIs(t, subscribe(user, "_INBOX.>"), nats.ErrPermissionViolation, "%s should not subscribe to the default inbox", user)
			assert.ErrorIs(t, subscribe(user, ">"), nats.ErrPermissionViolation, "%s should not subscribe to all subjects", user)
			for _, other := range users {
				if other != user {
					assert.ErrorIs(t, subscribe(user, inboxPrefix(other)+".>"), nats.ErrPermissionViolation,
						"%s should not subscribe to the inbox of %s", user, other)
				}
			}
		}
		for _, user := range users {
			assert.ErrorIs(t, subscribe(identityHubUser, inboxPrefix(user)+".>"), nats.ErrPermissionViolation,
				"identityhub should not subscribe to the inbox of %s", user)
		}
	})
}

// readLeastPrivilegeConfig returns the documented authorization block, optionally with an extra unrestricted admin user
// for test setup.
func readLeastPrivilegeConfig(t *testing.T, withAdmin bool) string {
	t.Helper()
	authorization, err := os.ReadFile(leastPrivilegeConfig)
	require.NoError(t, err)
	block := string(authorization)
	if withAdmin {
		require.Contains(t, block, "users = [")
		block = strings.Replace(block, "users = [", `users = [
    { user: "admin", password: "admin-secret" }`, 1)
	}
	return block
}

// identityHubUser is the documented user that is not a CFM component and keeps the default inbox of NATS clients.
const identityHubUser = "identityhub"

// inboxPrefix returns the documented inbox prefix of a CFM component, "_INBOX_<user>".
func inboxPrefix(user string) string {
	return "_INBOX_" + user
}

// connectAs opens a JetStream context for one of the documented users, whose password is "<user>-secret". The
// connection uses the documented inbox prefix of the user, as the component does through natsclient.InboxPrefixKey.
func connectAs(t *testing.T, uri string, user string) jetstream.JetStream {
	t.Helper()
	options := []nats.Option{nats.UserInfo(user, user+"-secret")}
	if user != identityHubUser {
		options = append(options, nats.CustomInboxPrefix(inboxPrefix(user)))
	}
	connection, err := nats.Connect(uri, options...)
	require.NoError(t, err)
	t.Cleanup(connection.Close)
	js, err := jetstream.New(connection)
	require.NoError(t, err)
	return js
}
