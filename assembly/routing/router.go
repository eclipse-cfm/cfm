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

package routing

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/spf13/viper"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

const (
	RouterKey system.ServiceType = "router:Router"
	// PortKey is the configuration key of the port the HTTP server listens on.
	PortKey = "httpPort"
)

// Configuration keys of the HTTP server, relative to the component's configuration prefix. With the standard
// environment variable mapping they translate to e.g. PM_HTTP_TLS_CERT for the Provision Manager.
const (
	// TLSCertFileKey and TLSKeyFileKey name the PEM certificate and private key the server serves TLS with. Without
	// them the server serves plain HTTP.
	TLSCertFileKey = "http.tls.cert"
	TLSKeyFileKey  = "http.tls.key"
	// ReadHeaderTimeoutKey is how long a client may take to send the request headers.
	ReadHeaderTimeoutKey = "http.readHeaderTimeout"
	// ReadTimeoutKey is how long a client may take to send a whole request, headers and body.
	ReadTimeoutKey = "http.readTimeout"
	// WriteTimeoutKey is how long the server may take to answer a request, counted from the end of its headers.
	WriteTimeoutKey = "http.writeTimeout"
	// IdleTimeoutKey is how long a keep-alive connection may stay open without a request.
	IdleTimeoutKey = "http.idleTimeout"
)

// Defaults of the HTTP server. The timeouts bound how long a client can hold a connection without sending a complete
// request or without reading the response, so that slow or stalled clients cannot exhaust the server's connections.
// The write timeout also counts the time the client takes to send the body, so it is longer than the read timeout.
const (
	DefaultReadHeaderTimeout = 10 * time.Second
	DefaultReadTimeout       = time.Minute
	DefaultWriteTimeout      = 2 * time.Minute
	DefaultIdleTimeout       = 2 * time.Minute
	// MaxHeaderBytes limits the size of the request line and headers of a request.
	MaxHeaderBytes = 64 << 10
)

// drainTimeout is how long the server waits for the requests in progress when it is stopped
const drainTimeout = 5 * time.Second

type RouterServiceAssembly struct {
	system.DefaultServiceAssembly
	server   *http.Server
	listener net.Listener
	router   *chi.Mux
	monitor  system.LogMonitor
	config   *viper.Viper
}

func (r *RouterServiceAssembly) Name() string {
	return "Router"
}

func (r *RouterServiceAssembly) Provides() []system.ServiceType {
	return []system.ServiceType{RouterKey}
}

func (r *RouterServiceAssembly) Requires() []system.ServiceType {
	return []system.ServiceType{}
}

func (r *RouterServiceAssembly) Init(ctx *system.InitContext) error {
	r.router = r.setupRouter(ctx.LogMonitor, ctx.Mode)
	ctx.Registry.Register(RouterKey, r.router)
	r.monitor = ctx.LogMonitor
	r.config = ctx.Config
	return nil
}

func (r *RouterServiceAssembly) Start(ctx *system.StartContext) error {
	port := r.config.GetInt(PortKey)
	server, err := newServer(r.config, ":"+strconv.Itoa(port), r.router)
	if err != nil {
		return err
	}
	r.server = server

	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return fmt.Errorf("failed to open the port of the HTTP server: %w", err)
	}
	r.listener = listener

	go func() {
		var err error
		if server.TLSConfig != nil {
			r.monitor.Infof("HTTPS server listening on [%d]", port)
			// The certificate is part of the TLS configuration
			err = server.ServeTLS(listener, "", "")
		} else {
			r.monitor.Infof("HTTP server listening on [%d]", port)
			err = server.Serve(listener)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			ctx.ReportFailure(fmt.Errorf("HTTP server failed: %w", err))
		}
	}()
	return nil
}

// newServer returns the HTTP server for the handler, configured from config.
//
// The query endpoints stream their results while they read them in a database transaction, so a client that reads
// slowly keeps a connection of the database pool. The write timeout bounds that time: once it has passed, the writes
// of the response fail, the stream is aborted and the transaction ends.
func newServer(config *viper.Viper, addr string, handler http.Handler) (*http.Server, error) {
	server := &http.Server{
		Addr:           addr,
		Handler:        handler,
		MaxHeaderBytes: MaxHeaderBytes,
	}

	timeouts := []struct {
		key          string
		defaultValue time.Duration
		target       *time.Duration
	}{
		{ReadHeaderTimeoutKey, DefaultReadHeaderTimeout, &server.ReadHeaderTimeout},
		{ReadTimeoutKey, DefaultReadTimeout, &server.ReadTimeout},
		{WriteTimeoutKey, DefaultWriteTimeout, &server.WriteTimeout},
		{IdleTimeoutKey, DefaultIdleTimeout, &server.IdleTimeout},
	}
	for _, timeout := range timeouts {
		value, err := durationFromConfig(config, timeout.key, timeout.defaultValue)
		if err != nil {
			return nil, err
		}
		*timeout.target = value
	}

	certFile := config.GetString(TLSCertFileKey)
	keyFile := config.GetString(TLSKeyFileKey)
	if (certFile == "") != (keyFile == "") {
		return nil, fmt.Errorf("TLS requires both %s and %s to be set", TLSCertFileKey, TLSKeyFileKey)
	}
	if certFile != "" {
		// Load the certificate now, so that a wrong file fails the start and not the first connection
		certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, fmt.Errorf("failed to load the TLS certificate of the HTTP server: %w", err)
		}
		server.TLSConfig = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{certificate},
		}
	}
	return server, nil
}

// durationFromConfig returns the duration configured under key, such as "30s", or defaultValue if the key is not set.
// A value that is not a positive duration is an error, so that a typo does not switch a timeout off.
func durationFromConfig(config *viper.Viper, key string, defaultValue time.Duration) (time.Duration, error) {
	if !config.IsSet(key) {
		return defaultValue, nil
	}
	value, err := time.ParseDuration(config.GetString(key))
	if err != nil {
		return 0, fmt.Errorf("invalid %s: %w", key, err)
	}
	if value <= 0 {
		return 0, fmt.Errorf("invalid %s: must be greater than zero", key)
	}
	return value, nil
}

// Finalize stops accepting requests and waits for the requests in progress, whose handlers use the services of other
// assemblies. The connections of requests that do not finish within drainTimeout are closed.
func (r *RouterServiceAssembly) Finalize() error {
	if r.server == nil {
		// The server configuration was rejected, so there is nothing to stop
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
	defer cancel()
	if err := r.server.Shutdown(ctx); err != nil {
		return errors.Join(fmt.Errorf("HTTP server did not finish its requests: %w", err), r.server.Close())
	}
	return nil
}

// SetupRouter configures and returns the HTTP router
func (r *RouterServiceAssembly) setupRouter(monitor system.LogMonitor, mode system.RuntimeMode) *chi.Mux {
	router := chi.NewRouter()

	router.Use(otelhttp.NewMiddleware("http"))
	if mode == system.DebugMode {
		router.Use(createLoggerHandler(monitor))
	}
	router.Use(middleware.Recoverer)

	return router
}

func createLoggerHandler(monitor system.LogMonitor) func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)

			defer func() {
				monitor.Debugw("http",
					"method", r.Method,
					"path", r.URL.Path,
					"status", ww.Status(),
					"bytes", ww.BytesWritten(),
					"duration", time.Since(start),
					"reqId", middleware.GetReqID(r.Context()),
				)
			}()

			next.ServeHTTP(ww, r)
		})
	}
}
