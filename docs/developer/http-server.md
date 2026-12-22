# The HTTP server

The Provision Manager serves its REST API and the health endpoints `/healthz` and `/readyz` with one HTTP server. Agents
start the same server for their health endpoints when `httpPort` is set. This page describes how the server is
configured. The keys are relative to the configuration prefix of the component, for example `pm` for the Provision
Manager, so `http.tls.cert` is the environment variable `PM_HTTP_TLS_CERT`.

| Key                      | Default | Description                                                                  |
|--------------------------|---------|------------------------------------------------------------------------------|
| `httpPort`               | `8181` for the Provision Manager | Port the server listens on                          |
| `http.tls.cert`          | not set | PEM file with the certificate of the server, followed by its chain           |
| `http.tls.key`           | not set | PEM file with the private key of the certificate                             |
| `http.readHeaderTimeout` | `10s`   | How long a client may take to send the request headers                       |
| `http.readTimeout`       | `1m`    | How long a client may take to send a whole request, headers and body         |
| `http.writeTimeout`      | `2m`    | How long a response may take, counted from the end of the request headers    |
| `http.idleTimeout`       | `2m`    | How long a keep-alive connection may stay open without a request             |

Durations are written as in Go, for example `30s` or `2m`. A value that is not a positive duration stops the component
at start, and so does a port that cannot be opened, for example because it is in use. If the server fails later, the
component shuts down and exits with an error.

When the component is stopped, the server accepts no new requests and gives the requests in progress 5 seconds to finish.

## Timeouts and limits

The timeouts bound how long a client can hold a connection without sending a complete request or reading the response,
so that slow or stalled clients cannot use up the connections of the server. The request line and headers of a request are limited to 64 KiB,
and the body of a request to 1 MiB.

The write timeout bounds how long a client can take to read a response. The query endpoints stream their results
while they read them in a database transaction, so without it a client that reads slowly would keep a connection of the
database pool. Once the timeout has passed, the server aborts the response, and the client sees a failed transfer. The
timeout counts from the end of the request headers, so it includes the time the client takes to send the body. Keep it
longer than `http.readTimeout`, and long enough for the largest page of a query (10000 entities) over the slowest
expected link.

## TLS

The server serves plain HTTP unless `http.tls.cert` and `http.tls.key` are both set. With them it serves only HTTPS, with
TLS 1.2 as the minimum version. Setting only one of the two keys, or naming a file that cannot be loaded, stops the
component at start. The certificate is read once at start, so the component has to be restarted after the certificate
is renewed.

TLS also applies to the health endpoints, because they are served by the same server. Liveness and readiness probes
then have to use HTTPS, for example `scheme: HTTPS` in a Kubernetes probe.

Bearer tokens are sent with every request to the API. Serve the API over TLS, either with these keys or with a proxy or
ingress in front of the component that terminates TLS.
