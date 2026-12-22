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
	"sync"
	"testing"
	"time"

	"github.com/eclipse-cfm/cfm/common/fixtures"
	"github.com/eclipse-cfm/cfm/common/lifecycleagent"
	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/natsclient"
	"github.com/eclipse-cfm/cfm/common/natsfixtures"
	"github.com/eclipse-cfm/cfm/pmanager/natsorchestration"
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
// namespace, nor read or write its orchestration state, nor consume its activities or responses, nor read the replies to
// the requests of another component.
func Test_VerifyLeastPrivilegeNatsUsers_NamespacesAreSeparated(t *testing.T) {
	// the denied requests of the subtests each run into their timeout, which adds up to about the usual test timeout
	ctx, cancel := context.WithTimeout(context.Background(), 2*testTimeout)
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

	t.Run("only the Provision Manager removes orchestration state from the bucket", func(t *testing.T) {
		const key = "default.finished-orchestration"
		_, err := nt.Client.KVStore.Put(ctx, key, []byte("{}"))
		require.NoError(t, err)

		purge := func(user string) error {
			purgeCtx, cancelPurge := context.WithTimeout(ctx, 2*time.Second)
			defer cancelPurge()
			// every user may look up the stream that backs the bucket
			kvStream, err := connectAs(t, nt.URI, user).Stream(purgeCtx, "KV_"+cfmBucket)
			require.NoError(t, err)
			return kvStream.Purge(purgeCtx, jetstream.WithPurgeSubject("$KV."+cfmBucket+"."+key))
		}

		for _, user := range []string{"test-activity-agent", "tmanager"} {
			err := purge(user)
			// an answer of the JetStream API, even an error, means that the request was permitted
			var apiErr *jetstream.APIError
			assert.Error(t, err, "%s should not purge the bucket", user)
			assert.False(t, errors.As(err, &apiErr), "%s was permitted to purge the bucket: %v", user, err)
		}
		_, err = nt.Client.KVStore.Get(ctx, key)
		require.NoError(t, err)

		require.NoError(t, purge("pmanager"))
		_, err = nt.Client.KVStore.Get(ctx, key)
		assert.ErrorIs(t, err, jetstream.ErrKeyNotFound)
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

	t.Run("a component creates its consumer with its own filter only", func(t *testing.T) {
		// the denied requests below take their time, so the subtest does not share the deadline of the test
		subCtx, cancelSub := context.WithTimeout(context.Background(), testTimeout)
		defer cancelSub()

		const activity = "test-activity"
		agentConsumer := natsclient.ConsumerName(model.DefaultNamespace, activity)
		secondAgentConsumer := natsclient.ConsumerName("second", activity)
		managerConsumer := natsclient.ConsumerName(model.DefaultNamespace, natsclient.CFMOrchestrationResponse)
		secondManagerConsumer := natsclient.ConsumerName("second", natsclient.CFMOrchestrationResponse)

		streams := map[string]jetstream.Stream{}
		for _, user := range []string{"tmanager", "pmanager", "test-activity-agent", "second-manager", "second-test-activity-agent"} {
			userStream, err := connectAs(t, nt.URI, user).Stream(subCtx, streamName)
			require.NoError(t, err)
			streams[user] = userStream
		}

		durable := func(name string, filter string) jetstream.ConsumerConfig {
			return jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: filter}
		}
		attempts := []struct {
			user   string
			what   string
			config jetstream.ConsumerConfig
		}{
			{"test-activity-agent", "the activities of another namespace",
				durable(agentConsumer, natsclient.Subject("second", activity))},
			// no consumer covers this subject, so the work-queue stream does not refuse the filter as overlapping
			{"test-activity-agent", "an activity type without an agent in another namespace",
				durable(agentConsumer, natsclient.Subject("second", "other-activity"))},
			{"test-activity-agent", "every subject of another namespace",
				durable(agentConsumer, natsclient.CFMSubjectPrefix+".second.>")},
			{"test-activity-agent", "every subject of the stream",
				durable(agentConsumer, natsclient.CFMStreamSubjects)},
			{"test-activity-agent", "the responses of its namespace",
				durable(agentConsumer, natsclient.ResponseSubject(model.DefaultNamespace, ""))},
			{"test-activity-agent", "the manifests of its namespace",
				durable(agentConsumer, natsclient.Subject(model.DefaultNamespace, natsclient.CFMOrchestration))},
			{"test-activity-agent", "the activities of another namespace with an ephemeral consumer",
				jetstream.ConsumerConfig{Name: agentConsumer, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: natsclient.Subject("second", "other-activity")}},
			{"test-activity-agent", "several filter subjects",
				jetstream.ConsumerConfig{Durable: agentConsumer, AckPolicy: jetstream.AckExplicitPolicy,
					FilterSubjects: []string{natsclient.Subject(model.DefaultNamespace, activity), natsclient.Subject("second", "other-activity")}}},
			{"test-activity-agent", "no filter subject",
				jetstream.ConsumerConfig{Durable: agentConsumer, AckPolicy: jetstream.AckExplicitPolicy}},
			{"second-test-activity-agent", "the activities of the default namespace",
				durable(secondAgentConsumer, natsclient.Subject(model.DefaultNamespace, "other-activity"))},
			{"tmanager", "the responses of another namespace",
				durable(managerConsumer, natsclient.ResponseSubject("second", ""))},
			{"tmanager", "every subject of another namespace",
				durable(managerConsumer, natsclient.CFMSubjectPrefix+".second.>")},
			{"tmanager", "the activities of its namespace",
				durable(managerConsumer, natsclient.Subject(model.DefaultNamespace, "other-activity"))},
			{"second-manager", "the responses of the default namespace",
				durable(secondManagerConsumer, natsclient.ResponseSubject(model.DefaultNamespace, ""))},
			{"pmanager", "the activities of a namespace",
				durable(natsclient.CFMOrchestrationConsumer, natsclient.Subject(model.DefaultNamespace, "other-activity"))},
		}

		// attemptAll sends every request and checks that the server did not carry out any of them
		attemptAll := func(t *testing.T) {
			t.Helper()
			errs := make([]error, len(attempts))
			var wg sync.WaitGroup
			for i, attempt := range attempts {
				wg.Add(1)
				go func() {
					defer wg.Done()
					attemptCtx, cancelAttempt := context.WithTimeout(subCtx, 2*time.Second)
					defer cancelAttempt()
					_, errs[i] = streams[attempt.user].CreateOrUpdateConsumer(attemptCtx, attempt.config)
				}()
			}
			wg.Wait()
			for i, attempt := range attempts {
				// The server does not answer a request that the permissions deny. An answer of the JetStream API, even
				// an error such as an overlapping filter, means that the request was permitted.
				var apiErr *jetstream.APIError
				assert.Error(t, errs[i], "%s should not consume %s", attempt.user, attempt.what)
				assert.False(t, errors.As(errs[i], &apiErr), "%s was permitted to ask for %s: %v", attempt.user, attempt.what, errs[i])
			}
		}

		// Before the components have created their consumers: a request would create the consumer
		attemptAll(t)
		for _, name := range []string{agentConsumer, managerConsumer, secondManagerConsumer, natsclient.CFMOrchestrationConsumer} {
			_, err := stream.Consumer(subCtx, name)
			assert.ErrorIs(t, err, jetstream.ErrConsumerNotFound, "consumer %s should not exist", name)
		}

		// Every component creates its consumers as it does on start, and again as it does on a restart
		provisionManager, err := natsclient.NewNatsClient(natsclient.ClientConfig{
			URL:         nt.URI,
			Bucket:      cfmBucket,
			Auth:        natsclient.UserInfoAuth{Username: "pmanager", Password: "pmanager-secret"},
			InboxPrefix: inboxPrefix("pmanager"),
		})
		require.NoError(t, err)
		t.Cleanup(provisionManager.Close)
		for range 2 {
			_, err = natsclient.SetupNamespaceConsumer(subCtx, streams["tmanager"], model.DefaultNamespace, natsclient.CFMOrchestrationResponse)
			require.NoError(t, err)
			_, err = natsclient.SetupNamespaceConsumer(subCtx, streams["second-manager"], "second", natsclient.CFMOrchestrationResponse)
			require.NoError(t, err)
			_, err = natsclient.SetupActivityConsumer(subCtx, streams["test-activity-agent"], model.DefaultNamespace, activity)
			require.NoError(t, err)
			_, err = natsclient.SetupActivityConsumer(subCtx, streams["second-test-activity-agent"], "second", activity)
			require.NoError(t, err)
			_, err = natsclient.SetupOrchestrationConsumer(subCtx, streams["pmanager"])
			require.NoError(t, err)
			_, err = natsorchestration.SetupIndexWatcherConsumer(subCtx, provisionManager, cfmBucket)
			require.NoError(t, err)
		}

		// Now that the consumers exist: a request would change their filter
		attemptAll(t)
		filters := map[string]string{
			agentConsumer:                       natsclient.Subject(model.DefaultNamespace, activity),
			secondAgentConsumer:                 natsclient.Subject("second", activity),
			managerConsumer:                     natsclient.ResponseSubject(model.DefaultNamespace, ""),
			secondManagerConsumer:               natsclient.ResponseSubject("second", ""),
			natsclient.CFMOrchestrationConsumer: natsclient.CFMOrchestrationSubjects,
		}
		for name, filter := range filters {
			consumer, err := stream.Consumer(subCtx, name)
			require.NoError(t, err, "consumer %s should exist", name)
			assert.Equal(t, filter, consumer.CachedInfo().Config.FilterSubject, "filter of consumer %s", name)
			assert.Empty(t, consumer.CachedInfo().Config.FilterSubjects, "filters of consumer %s", name)
		}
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
