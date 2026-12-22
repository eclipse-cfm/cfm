# Running CFM on Postgres

The Provision Manager (PM) stores its definitions and its orchestration index in Postgres when the key `postgres` is
`true` and `dsn` holds the connection string (`PM_POSTGRES=true` and `PM_DSN` in environment variables). When `postgres`
is `false` or not set, it keeps them in memory, which is only suitable for development: they are lost on restart. In
production mode, the PM still starts without Postgres, but logs a warning. Any other value of `postgres` stops the PM at
startup. The state of running orchestrations is kept in the NATS key-value bucket in both cases.

Managers that build on the engine can use the same storage library (`common/sqlstore`) and the same keys. The Tenant
Manager of [cfm-dataspace](https://github.com/eclipse-cfm/cfm-dataspace), for example, is configured with `TM_POSTGRES`
and `TM_DSN`.

## Connection pool

Each replica keeps a bounded pool of connections. Size it so that the pools of all replicas of all components that use
the database stay below the server's `max_connections`, leaving room for administrative connections.

| Key                   | Description                                                                 | Default |
|-----------------------|-----------------------------------------------------------------------------|---------|
| `db.maxOpenConns`     | Maximum number of open connections, in use or idle                          | 25      |
| `db.maxIdleConns`     | Maximum number of idle connections kept for reuse, at most `maxOpenConns`   | 10      |
| `db.connMaxLifetime`  | Maximum time a connection is reused, for example `30m`                      | 30m     |
| `db.connMaxIdleTime`  | Maximum time a connection stays idle before it is closed                    | 5m      |

A request uses a single connection: store calls made while a transaction is open join that transaction.

## Schema

Each component creates its tables on startup if they don't exist. The statements run in one transaction under a
Postgres advisory lock, so replicas, and a manager and the PM sharing a database, can start at the same time.

## Orchestration index

The PM fills the orchestration index from the updates of the key-value bucket. An update that cannot be written, for
example while the database is unavailable, is delivered again after 5 seconds. The delay doubles with every delivery
up to 5 minutes. After 25 redeliveries, which is about 100 minutes, the PM drops the update and logs an error.

An update that the index can never store, such as a value that is too long for its column, is dropped at once with an
error in the log. The PM rejects the IDs of such orchestrations when they are started, so this only concerns
orchestrations that were started by an earlier version.

The entry of a finished orchestration is removed together with its state after `orchestration.retention`, see
[Clean-up of finished orchestrations](../nats/README.md#clean-up-of-finished-orchestrations). The clean-up finds the
orchestrations through the index. Without Postgres, the index is lost when the PM restarts, so the state of
orchestrations that finished before the restart is not removed.
