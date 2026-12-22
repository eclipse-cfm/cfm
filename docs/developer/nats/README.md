# Securing the NATS control plane

CFM components coordinate exclusively through NATS: managers start orchestrations, the Provision Manager (PM) and
orchestration agents execute them and keep their state in a JetStream key-value bucket, and lifecycle agents react to
CloudEvents. Every component trusts the messages it receives, so anyone who can publish to the bus can start
orchestrations, forge their outcome or trigger lifecycle agents. The broker is therefore the security boundary of the
control plane and must be locked down in every non-development deployment.

The examples in this document use the components of the dataspace variant,
[cfm-dataspace](https://github.com/eclipse-cfm/cfm-dataspace): the Tenant Manager (TM) as the manager of the namespace
`default`, and its key management lifecycle agent, which reacts to the key pair events of IdentityHub. With them,
anyone who can publish to the bus can deploy or dispose participants, mark deployments as active or swap signing keys.
The same rules apply to any other manager and agent.

## 1. Authenticate every connection

Each component reads its NATS authentication from configuration, relative to its configuration prefix (for example
`PM_`, the prefix of a manager such as `TM_`, or the agent's prefix in environment variables):

| Key                     | Description                                                                      |
|-------------------------|----------------------------------------------------------------------------------|
| `nats.auth.method`      | `none` (default), `userinfo`, `token`, `nkey` or `credentials`                   |
| `nats.auth.username`    | User name for `userinfo`                                                         |
| `nats.auth.password`    | Password for `userinfo`                                                          |
| `nats.auth.token`       | Token for `token`                                                                |
| `nats.auth.nkeySeedFile`| NKey seed file for `nkey`                                                        |
| `nats.auth.credsFile`   | JWT credentials file for `credentials` (decentralized/operator mode)             |
| `nats.auth.allowAnonymous` | Must be `true` to connect without authentication in production mode          |

Components run in production mode unless started with `-mode development` or `-mode debug`. In production mode a
component refuses to start when `nats.auth.method` is unset or `none`, unless `nats.auth.allowAnonymous` is explicitly
set to `true`. Use that flag only for local setups and tests against an unsecured broker.

Prefer `nkey` or `credentials`: the secret never leaves the component, and per-user permissions (section 3) can be
managed centrally with operator JWTs.

### Which components read these keys

| Component                                              | Prefix                         | How                                                                 |
|--------------------------------------------------------|--------------------------------|---------------------------------------------------------------------|
| Provision Manager                                      | `pm` (`PM_NATS_AUTH_METHOD`)   | Built in                                                            |
| Activity agent built on `pmanager/natsagent`           | `LauncherConfig.ConfigPrefix`  | Built in, no code in the agent                                      |
| Lifecycle agent built on `common/lifecycleagent`       | `LauncherConfig.ConfigPrefix`  | Built in, no code in the agent                                      |
| A manager, or any other component with its own client  | Its own                        | `natsclient.AuthFromConfig` and `natsclient.TLSFromConfig`, see below |

A key is read from the configuration file of the component or from an environment variable: the prefix and the key in
upper case, with `.` replaced by `_`. `nats.auth.nkeySeedFile` of the Provision Manager is `PM_NATS_AUTH_NKEYSEEDFILE`.

A component that creates its own NATS client resolves the settings in the same way as the built-in components, so that
it is configured with the same keys:

```go
config := system.LoadConfigOrPanic("mymanager")
mode := runtime.LoadMode()

auth, err := natsclient.AuthFromConfig(config, mode) // refuses an anonymous connection in production mode
if err != nil {
	return err
}
client, err := natsclient.NewNatsClient(natsclient.ClientConfig{
	URL:         config.GetString("uri"),
	Bucket:      config.GetString("bucket"),
	Auth:        auth,
	TLS:         natsclient.TLSFromConfig(config),
	InboxPrefix: config.GetString(natsclient.InboxPrefixKey), // section 3
})
```

[`samples/manager`](../../../samples/manager/main.go) resolves its settings in this way, except that it always passes
the development mode, so that it also runs against a local NATS without authentication. The
[samples](../../../samples/README.md#use-authenticated-nats) run the Provision Manager, an agent and a manager against
a NATS server with one user per component.

### Examples

Each example shows the user in the NATS server configuration and the settings of the Provision Manager. The other
components are configured in the same way, with their own prefix and their own user.

**User name and password** (`userinfo`)

```
authorization {
  users = [
    { user: "pmanager", password: "pmanager-secret", permissions: $PMANAGER }
  ]
}
```

```sh
PM_NATS_AUTH_METHOD=userinfo
PM_NATS_AUTH_USERNAME=pmanager
PM_NATS_AUTH_PASSWORD=pmanager-secret
```

The server also accepts a bcrypt hash as the password, created with `nats server passwd`, so that the configuration
file does not contain the clear text.

**Token** (`token`)

```
authorization {
  token: "s3cr3t-t0ken"
}
```

```sh
PM_NATS_AUTH_METHOD=token
PM_NATS_AUTH_TOKEN=s3cr3t-t0ken
```

A token is shared by all clients of the server, so the components cannot be told apart and cannot get different
permissions. Use it only where a single shared secret is acceptable.

**NKey** (`nkey`)

Create a key pair for each component, for example with `nk -gen user -pubout`, which prints the seed (`SU...`) and the
public key (`U...`). The server only knows the public key; the component signs the server's challenge with the seed,
which it reads from a file:

```
authorization {
  users = [
    { nkey: "UDXU4RCSJNZOIQHZNWXHXORDPRTGNJAHAHFRGZNEEJCPQTT2M7NLCNF4", permissions: $PMANAGER }
  ]
}
```

```sh
PM_NATS_AUTH_METHOD=nkey
PM_NATS_AUTH_NKEYSEEDFILE=/etc/cfm/pmanager.nk
```

**JWT credentials** (`credentials`)

In the decentralized (operator) mode of NATS, users and their permissions are issued as JWTs, for example with
[`nsc`](https://docs.nats.io/using-nats/nats-tools/nsc), and the server configuration contains no users. The component
reads its JWT and its seed from a credentials file:

```sh
nsc add user --account CFM --name pmanager --allow-pub 'event.>' --deny-pub 'event.*.cfm-orchestration' ...
nsc generate creds --account CFM --name pmanager > /etc/cfm/pmanager.creds
```

```sh
PM_NATS_AUTH_METHOD=credentials
PM_NATS_AUTH_CREDSFILE=/etc/cfm/pmanager.creds
```

The subjects of the permissions are the same as in [`least-privilege.conf`](least-privilege.conf).

### Errors at startup

Authentication is checked when a component starts. A component that cannot authenticate does not start: it panics
with one of the following messages.

| Situation                                                   | Message                                                                                                  |
|-------------------------------------------------------------|----------------------------------------------------------------------------------------------------------|
| No method, or `none`, in production mode                    | `anonymous NATS connections are not allowed in production mode: set nats.auth.method to one of ...`      |
| An unknown method                                           | `unsupported NATS authentication method`                                                                 |
| A method without its values, for example `userinfo` without a password | `user/password authentication requires nats.auth.username and nats.auth.password to be set`  |
| The seed file or the credentials file cannot be read        | `failed to load NKey seed file ...` or `failed to read credentials file ...`                             |
| The server rejects the credentials, or requires them        | `unable to access jetstream key value store with bucket ...: nats: connection closed`                    |

The last message does not mention authentication, because the client only sees that the server closed the connection.
The log of the NATS server has the reason, for example `authentication error - User "pmanager"`. See
[#259](https://github.com/eclipse-cfm/cfm/issues/259).

A user that authenticates but lacks a permission fails at the operation that needs it, often at startup, when the
component creates its consumer. The client logs
`nats: permissions violation: Permissions Violation for Publish to "<subject>"` at once, and the server logs a
`Publish Violation` with the user and the subject. The operation itself gets no answer from the server and only fails
when it times out. The subject in the message is what to add to the permissions of the user, see section 3, and
[#260](https://github.com/eclipse-cfm/cfm/issues/260) for the delay.

## 2. Encrypt the connection

| Key                | Description                                                                         |
|--------------------|-------------------------------------------------------------------------------------|
| `nats.tls.enabled` | Require TLS and verify the server against the system trust store                    |
| `nats.tls.ca`      | PEM CA bundle used to verify the server instead of the system trust store            |
| `nats.tls.cert`    | PEM client certificate for mutual TLS                                               |
| `nats.tls.key`     | PEM private key of the client certificate                                           |

Setting any of the file keys enables TLS. Setting `nats.tls.cert` and `nats.tls.key` enables mutual TLS, which the
server can require with `verify: true` (or map certificates to users with `verify_and_map: true`). A `tls://` server URL
also enforces TLS against the system trust store.

## 3. Give each component least-privilege permissions

Authentication alone still lets every component publish anything. Give each component its own NATS user (or JWT user)
restricted to the subjects it needs. [`least-privilege.conf`](least-privilege.conf) is a complete authorization block
for a NATS server configuration that does this for the TM, the PM, an orchestration agent, the key management lifecycle
agent and IdentityHub, and for a second manager and its agent in their own namespace (see
[Namespaces](../namespaces.md)). The end-to-end tests `Test_VerifyLeastPrivilegeNatsUsers_KeyManagementEvents` and
`Test_VerifyLeastPrivilegeNatsUsers_NamespacesAreSeparated` in [`e2e/e2etests`](../../../e2e/e2etests) run the key event
flow and the namespace checks against exactly this file, so it stays in sync with the subjects the code uses. The
end-to-end tests of cfm-dataspace run the deploy and dispose flows of the Tenant Manager with the same permissions.

What the permissions enforce:

| Subject                                        | Published by                                        | Consumed by                         |
|------------------------------------------------|-----------------------------------------------------|-------------------------------------|
| `event.<namespace>.cfm-orchestration`          | The manager of the namespace only (TM for `default`) | PM                                  |
| `event.<namespace>.cfm-orchestration-response` | PM and the orchestration agents of the namespace    | The manager of the namespace        |
| `event.<namespace>.<activity-type>`            | PM and the orchestration agents of the namespace    | Agent for the type in the namespace |
| `$KV.<bucket>.<namespace>.>` (orchestration state) | PM and the orchestration agents of the namespace | PM (index watcher)                  |
| `events.keypair.>` (example of lifecycle events) | IdentityHub only                                  | Key management agent                |

Adapting the file to a deployment:

- Replace `cfm-stream`, `cfm-bucket` and `cfm-events` with the configured stream and bucket names.
- Add one manager user per namespace, and one orchestration agent user per namespace and activity type, replacing
  `second` and `test-activity` in their subjects. The durable consumer name is `<namespace>~<activity-type>` with `.`
  replaced by `-` in the activity type, and the durable consumer of a manager's responses is
  `<namespace>~cfm-orchestration-response`. An agent reads its namespace from the configuration key `namespace`. The
  permission to create a consumer also names its filter subject, see
  [Pin the filter subject of each consumer](#pin-the-filter-subject-of-each-consumer).
- Add one lifecycle agent user per agent. Its durable consumer name is the lower-cased agent name with spaces, `.`, `/`,
  `*` and `>` replaced by `-`. Grant `$JS.API.STREAM.UPDATE.<events-stream>` only if the agent is configured to create
  the event stream itself.
- If the orchestration stream and the KV bucket are provisioned out of band (section 4), remove
  `$JS.API.STREAM.CREATE.<stream>` and `$JS.API.STREAM.CREATE.KV_<bucket>` from all users. Components only call them
  when the stream or bucket does not exist.

### Pin the filter subject of each consumer

A component creates its consumer with a request to the subject
`$JS.API.CONSUMER.CREATE.<stream>.<consumer>.<filter subject>`. The name of the consumer alone does not say which
messages it receives. A permission that ends in `<consumer>.>` lets the user choose the filter, so the agent of one
namespace could create its own consumer with a filter on the subjects of another namespace and take its messages.

The permissions therefore name the whole request subject:

```
"$JS.API.CONSUMER.CREATE.cfm-stream.default~test-activity.event.default.test-activity"
```

| Consumer                                       | Created by                     | Filter subject                                 |
|------------------------------------------------|--------------------------------|------------------------------------------------|
| `<namespace>~<activity-type>`                  | Agent for the type             | `event.<namespace>.<activity-type>`            |
| `<namespace>~cfm-orchestration-response`       | The manager of the namespace   | `event.<namespace>.cfm-orchestration-response` |
| `<namespace>~<replyTo>`                        | A manager that sets `replyTo`  | `event.<namespace>.<replyTo>`                  |
| `~cfm-orchestration`                           | PM                             | `event.*.cfm-orchestration`                    |
| `pmanager-index-watcher` (on `KV_<bucket>`)    | PM                             | `$KV.<bucket>.>`                               |

- In the consumer name and in the filter subject, `.` in the activity type is replaced by `-`.
- The filter of the PM contains wildcards. They are part of the request subject as they are, so the permission repeats
  them.
- A request without a filter, or with several filter subjects, goes to `$JS.API.CONSUMER.CREATE.<stream>.<consumer>`,
  which these permissions do not allow. The consumer of a lifecycle agent has several filter subjects, so its
  permission names the consumer only, and the agent can read every subject of the event stream.

The end-to-end test `Test_VerifyLeastPrivilegeNatsUsers_NamespacesAreSeparated` checks that every component can create
its consumer, and that none can create or change it with the filter of another namespace or of another component.

### Give each component its own inbox

A NATS client receives the replies to its requests on inbox subjects: the orchestration state it reads from the bucket,
the messages it fetches from its consumer and the answers of the JetStream API. By default every client uses the prefix
`_INBOX`, so a user that may subscribe to `_INBOX.>` can read the replies of all other users, across namespaces.

Each component therefore gets an inbox prefix of its own, and its user may only subscribe to that prefix:

| Key                | Description                                                                                         |
|--------------------|-----------------------------------------------------------------------------------------------------|
| `nats.inboxPrefix` | Prefix of the reply subjects of the component, for example `_INBOX_pmanager`. Unset: the NATS default `_INBOX` |

```sh
PM_NATS_INBOXPREFIX=_INBOX_pmanager
```

```
PMANAGER = {
  publish = { ... }
  subscribe = { allow = ["_INBOX_pmanager.>"] }
}
```

- `least-privilege.conf` uses `_INBOX_<user>` for every CFM component. Any literal subject without wildcards works, as
  long as no subscribe permission of another user covers it. Do not put it under `_INBOX.`, which a client without a
  prefix uses.
- The Provision Manager and the agents built on `pmanager/natsagent` or `common/lifecycleagent` read the key without
  any code. A component with its own client passes it as `ClientConfig.InboxPrefix`, as in the
  [example of section 1](#which-components-read-these-keys).
- The prefix and the permission must match. A component whose user may not subscribe to its inbox prefix receives no
  reply: its first request at startup times out, and the log of the NATS server shows a `Subscription Violation`.
- A client that is not a CFM component, such as IdentityHub in the example, keeps the default `_INBOX.>`. It cannot
  read the replies of the CFM components, because none of them uses that prefix.

The end-to-end test `Test_VerifyLeastPrivilegeNatsUsers_NamespacesAreSeparated` checks that a component cannot subscribe
to the inbox of another one or to the shared default.

### Known limitations

The permissions narrow what a compromised component can do, but some trust remains by design:

- **Orchestration agents can publish responses and write orchestration state.** The executor that completes an
  orchestration runs inside the agent, so every agent may publish the responses of its namespace and update the
  orchestration state of its namespace. A manager should mitigate forged or replayed responses by only applying a
  response whose `manifestId` matches an orchestration it started (or the PM's auto-compensation of it), as the TM
  does, but an agent can still forge the outcome of an in-flight orchestration. Signing envelopes would close this
  gap.
- **Orchestration agents can trigger and report activities.** An agent runs an activity message only if the stored
  orchestration has an activity with that ID and of the agent's type, and it uses the stored type and discriminator, not
  those of the message. Any other message is terminated and logged. Every component that may publish to an activity
  subject of the namespace can still make the agent run an activity of a stored orchestration before its turn or more
  than once, as long as the activity has not completed. An agent can also report any result, and set any processing and
  output data, for an activity it was asked to run.
- **All components may create the KV bucket.** The shared client setup creates the bucket on start when it is missing,
  so even managers and lifecycle agents need `$JS.API.STREAM.CREATE.KV_<bucket>` unless the bucket is provisioned out of
  band. No component needs to update an existing bucket, and only a stream created before namespaces were introduced
  needs to be updated once, see [Namespaces](../namespaces.md#upgrading).

## 4. Make JetStream resources durable

CFM keeps orchestration messages in the orchestration stream (`<prefix>_STREAM`), orchestration state in the KV bucket
(`<prefix>_BUCKET`, backed by the stream `KV_<bucket>`) and lifecycle events in the event stream. A component creates the
orchestration stream and the bucket when they are missing, and a lifecycle agent creates the event stream only with
`createStream=true`. Existing streams and buckets are not changed, so their configuration is whatever they were created
with. The one exception is an orchestration stream created before namespaces were introduced: its subjects are widened
from `event.*` to `event.>`.

When a component creates one of them, it uses file storage and these settings:

| Key                               | Description                                                                 |
|-----------------------------------|-----------------------------------------------------------------------------|
| `nats.jetstream.replicas`         | Replicas of each created stream and of the KV bucket (default 1, at most 5) |
| `nats.jetstream.stream.maxAge`    | Maximum message age in created streams, e.g. `168h` (default unlimited)     |
| `nats.jetstream.stream.maxBytes`  | Maximum size of each created stream in bytes (default unlimited)            |
| `nats.jetstream.kv.maxBytes`      | Maximum size of the KV bucket in bytes (default unlimited)                  |

On a clustered NATS, use 3 replicas, so that orchestrations keep running and no messages or state are lost when a
server goes down. Set the same values on every component, because whichever starts first creates the resources.

Keep these in mind when setting limits:

- A message that exceeds `stream.maxAge` is removed even if it was never processed, so the age must exceed the longest
  time an orchestration activity may wait in the stream.
- The KV bucket holds the state of every orchestration until the Provision Manager removes it, see
  [Clean-up of finished orchestrations](#clean-up-of-finished-orchestrations). Once the bucket reaches `kv.maxBytes`,
  writes fail and orchestrations stop. Do not set a TTL on the bucket: it would also remove orchestrations that are
  still running but have not been updated for a while.
- A response stays in the stream until a manager consumes it, see [Responses](#responses).

For production deployments, prefer provisioning the streams and the bucket out of band, for example with
[NACK](https://github.com/nats-io/nack) or a Helm job, so their configuration is under version control. Create them
with the same name, subjects and retention policy that CFM uses: a work queue stream on `event.>` for orchestrations, a
KV bucket with history 1, and an interest-based stream on the lifecycle event subjects. Changing replicas or limits
later is then done on the server, for example with `nats stream edit`.

### Clean-up of finished orchestrations

The Provision Manager removes orchestrations that completed or failed longer ago than the retention. It removes their
state from the KV bucket and their entry from the orchestration index, in all namespaces. Running orchestrations are
never removed.

| Key                       | Description                                                                                   |
|---------------------------|-----------------------------------------------------------------------------------------------|
| `orchestration.retention` | How long a finished orchestration is kept, e.g. `168h` (default `720h`, which is 30 days). `0` switches the clean-up off |

- The clean-up runs when the Provision Manager starts and then every hour. Every replica runs it.
- The retention is also the time in which a manifest ID is de-duplicated. After it, a manifest with the same ID starts a
  new orchestration. Choose a retention that is longer than the time in which a manager may send a manifest again.
- The API no longer returns an orchestration that was removed.
- The clean-up starts with the first version that supports it. It then also removes orchestrations that finished before
  the upgrade. To keep them, set the retention before the upgrade.
- The user of the Provision Manager needs the permission to publish to `$JS.API.STREAM.PURGE.KV_<bucket>`. Without it
  the Provision Manager still runs, but it logs a warning at every clean-up and removes nothing.
- The state of orchestrations that is not in the index is not removed. This concerns orchestrations stored before
  [namespaces](../namespaces.md#upgrading) were introduced, and those whose update could not be
  [indexed](../postgres/README.md#orchestration-index).

### Responses

The response of an orchestration is kept in the stream until a manager consumes it. An orchestration that is started
with the REST API without a `replyTo` publishes no response, since nobody is known to consume it. To receive one, set
`replyTo`. The value `cfm-orchestration-response` selects the default response subject.

The agent that finishes an orchestration publishes its response. An agent that is built with an earlier version of
`pmanager/natsagent` publishes a response in every case, so update the agents too.

Responses that are published but never consumed are only removed by `nats.jetstream.stream.maxAge`. Responses that piled
up before the upgrade can be removed once, if no manager consumes the responses of the namespace:

```sh
nats stream purge <stream> --subject event.<namespace>.cfm-orchestration-response
```
