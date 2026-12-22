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

package routing

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeTestCertificate writes a self-signed certificate for 127.0.0.1 and its key to a temporary directory and returns
// the two file names and a pool that trusts the certificate.
func writeTestCertificate(t *testing.T) (string, string, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "cfm-test-server"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)

	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.pem")
	keyFile := filepath.Join(dir, "server-key.pem")
	require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	require.NoError(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600))

	certificate, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	pool.AddCert(certificate)
	return certFile, keyFile, pool
}

// startTestRouter starts the router assembly with the configuration on a free port, with the route GET /ping, and
// returns the address the server listens on.
func startTestRouter(t *testing.T, config *viper.Viper) string {
	t.Helper()
	config.Set(PortKey, 0)
	assembly := &RouterServiceAssembly{}
	ctx := &system.InitContext{StartContext: system.StartContext{
		Registry:   system.NewServiceRegistry(),
		LogMonitor: system.NoopMonitor{},
		Config:     config,
		Mode:       system.ProductionMode,
	}}
	require.NoError(t, assembly.Init(ctx))
	assembly.router.Get("/ping", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("pong"))
	})
	require.NoError(t, assembly.Start(&ctx.StartContext))
	t.Cleanup(func() { _ = assembly.Finalize() })
	require.NotNil(t, assembly.listener, "the server must listen")

	_, port, err := net.SplitHostPort(assembly.listener.Addr().String())
	require.NoError(t, err)
	return net.JoinHostPort("127.0.0.1", port)
}

func TestNewServer_Defaults(t *testing.T) {
	server, err := newServer(viper.New(), ":8181", http.NotFoundHandler())

	require.NoError(t, err)
	assert.Equal(t, ":8181", server.Addr)
	assert.Equal(t, DefaultReadHeaderTimeout, server.ReadHeaderTimeout)
	assert.Equal(t, DefaultReadTimeout, server.ReadTimeout)
	assert.Equal(t, DefaultIdleTimeout, server.IdleTimeout)
	assert.Equal(t, DefaultWriteTimeout, server.WriteTimeout)
	assert.Equal(t, MaxHeaderBytes, server.MaxHeaderBytes)
	assert.Nil(t, server.TLSConfig, "TLS is off unless a certificate is configured")
}

func TestNewServer_ConfiguredTimeouts(t *testing.T) {
	config := viper.New()
	config.Set(ReadHeaderTimeoutKey, "3s")
	config.Set(ReadTimeoutKey, "45s")
	config.Set(WriteTimeoutKey, "90s")
	config.Set(IdleTimeoutKey, "5m")

	server, err := newServer(config, ":8181", http.NotFoundHandler())

	require.NoError(t, err)
	assert.Equal(t, 3*time.Second, server.ReadHeaderTimeout)
	assert.Equal(t, 45*time.Second, server.ReadTimeout)
	assert.Equal(t, 90*time.Second, server.WriteTimeout)
	assert.Equal(t, 5*time.Minute, server.IdleTimeout)
}

// A client that stops reading a streamed response cannot keep the handler writing past the write timeout
func TestNewServer_WriteTimeoutEndsAStalledResponse(t *testing.T) {
	config := viper.New()
	config.Set(WriteTimeoutKey, "200ms")
	writeErr := make(chan error, 1)
	server, err := newServer(config, "127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 64<<10)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := w.Write(chunk); err != nil {
				writeErr <- err
				return
			}
			w.(http.Flusher).Flush()
			time.Sleep(10 * time.Millisecond)
		}
		writeErr <- nil
	}))
	require.NoError(t, err)

	listener, err := net.Listen("tcp", server.Addr)
	require.NoError(t, err)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	// send a request and never read the response
	conn, err := net.Dial("tcp", listener.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, err = conn.Write([]byte("GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"))
	require.NoError(t, err)

	select {
	case err := <-writeErr:
		require.Error(t, err, "the handler kept writing for the whole test")
	case <-time.After(15 * time.Second):
		t.Fatal("the handler did not finish")
	}
}

func TestNewServer_InvalidTimeouts(t *testing.T) {
	for _, key := range []string{ReadHeaderTimeoutKey, ReadTimeoutKey, WriteTimeoutKey, IdleTimeoutKey} {
		for _, value := range []string{"soon", "10", "0s", "-5s"} {
			t.Run(key+"="+value, func(t *testing.T) {
				config := viper.New()
				config.Set(key, value)

				_, err := newServer(config, ":8181", http.NotFoundHandler())

				require.ErrorContains(t, err, "invalid "+key)
			})
		}
	}
}

func TestNewServer_TLS(t *testing.T) {
	certFile, keyFile, _ := writeTestCertificate(t)

	t.Run("certificate and key", func(t *testing.T) {
		config := viper.New()
		config.Set(TLSCertFileKey, certFile)
		config.Set(TLSKeyFileKey, keyFile)

		server, err := newServer(config, ":8181", http.NotFoundHandler())

		require.NoError(t, err)
		require.NotNil(t, server.TLSConfig)
		assert.Equal(t, uint16(tls.VersionTLS12), server.TLSConfig.MinVersion)
		assert.Len(t, server.TLSConfig.Certificates, 1)
	})

	t.Run("certificate without key", func(t *testing.T) {
		config := viper.New()
		config.Set(TLSCertFileKey, certFile)

		_, err := newServer(config, ":8181", http.NotFoundHandler())

		require.ErrorContains(t, err, "TLS requires both http.tls.cert and http.tls.key")
	})

	t.Run("key without certificate", func(t *testing.T) {
		config := viper.New()
		config.Set(TLSKeyFileKey, keyFile)

		_, err := newServer(config, ":8181", http.NotFoundHandler())

		require.ErrorContains(t, err, "TLS requires both http.tls.cert and http.tls.key")
	})

	t.Run("missing file", func(t *testing.T) {
		config := viper.New()
		config.Set(TLSCertFileKey, filepath.Join(t.TempDir(), "missing.pem"))
		config.Set(TLSKeyFileKey, keyFile)

		_, err := newServer(config, ":8181", http.NotFoundHandler())

		require.ErrorContains(t, err, "failed to load the TLS certificate")
	})
}

// A wrong server configuration fails the start, and the assembly can still be shut down.
func TestRouterServiceAssembly_RejectsInvalidConfiguration(t *testing.T) {
	config := viper.New()
	config.Set(PortKey, 0)
	config.Set(ReadTimeoutKey, "soon")
	assembly := &RouterServiceAssembly{}
	ctx := &system.InitContext{StartContext: system.StartContext{
		Registry:   system.NewServiceRegistry(),
		LogMonitor: system.NoopMonitor{},
		Config:     config,
		Mode:       system.ProductionMode,
	}}
	require.NoError(t, assembly.Init(ctx))

	require.ErrorContains(t, assembly.Start(&ctx.StartContext), "invalid "+ReadTimeoutKey)
	require.NotPanics(t, func() { require.NoError(t, assembly.Finalize()) })
}

func TestRouterServiceAssembly_ServesPlainHTTPByDefault(t *testing.T) {
	addr := startTestRouter(t, viper.New())

	response, err := http.Get("http://" + addr + "/ping")

	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, "pong", string(body))
}

func TestRouterServiceAssembly_ServesTLS(t *testing.T) {
	certFile, keyFile, pool := writeTestCertificate(t)
	config := viper.New()
	config.Set(TLSCertFileKey, certFile)
	config.Set(TLSKeyFileKey, keyFile)
	addr := startTestRouter(t, config)

	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}},
	}
	response, err := client.Get("https://" + addr + "/ping")
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, "pong", string(body))
	require.NotNil(t, response.TLS)
	assert.GreaterOrEqual(t, response.TLS.Version, uint16(tls.VersionTLS12))

	// A plain HTTP request to the TLS port is not served
	plain, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + addr + "/ping")
	if err == nil {
		defer plain.Body.Close()
		assert.Equal(t, http.StatusBadRequest, plain.StatusCode)
	}
}

// A client that does not finish its request headers is disconnected after the read header timeout.
func TestRouterServiceAssembly_DisconnectsSlowHeaders(t *testing.T) {
	config := viper.New()
	config.Set(ReadHeaderTimeoutKey, "300ms")
	addr := startTestRouter(t, config)

	conn, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.Write([]byte("GET /ping HTTP/1.1\r\nHost: localhost\r\n"))
	require.NoError(t, err)

	// Without the timeout the server waits for the rest of the headers and the read runs into its deadline
	start := time.Now()
	require.NoError(t, conn.SetReadDeadline(start.Add(5*time.Second)))
	_, err = io.ReadAll(conn)
	require.NoError(t, err, "the server must close the connection")
	assert.Less(t, time.Since(start), 3*time.Second)
}

// A client that finishes its headers in time is served even if the connection then stays idle for a while.
func TestRouterServiceAssembly_ServesCompleteRequestWithShortTimeouts(t *testing.T) {
	config := viper.New()
	config.Set(ReadHeaderTimeoutKey, "300ms")
	addr := startTestRouter(t, config)

	response, err := http.Get("http://" + addr + "/ping")

	require.NoError(t, err)
	defer response.Body.Close()
	assert.Equal(t, http.StatusOK, response.StatusCode)
}

// A port that is already in use fails the start, so that the process does not keep running without an API.
func TestRouterServiceAssembly_FailsWhenPortIsInUse(t *testing.T) {
	listener, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	defer listener.Close()
	config := viper.New()
	config.Set(PortKey, listener.Addr().(*net.TCPAddr).Port)
	assembler := system.NewServiceAssembler(system.NoopMonitor{}, config, system.ProductionMode)
	assembler.Register(&RouterServiceAssembly{})

	require.ErrorContains(t, assembler.Assemble(), "failed to open the port of the HTTP server")
}

func TestRouterServiceAssembly_ReportsFailedServer(t *testing.T) {
	config := viper.New()
	config.Set(PortKey, 0)
	router := &RouterServiceAssembly{}
	assembler := system.NewServiceAssembler(system.NoopMonitor{}, config, system.ProductionMode)
	assembler.Register(router)
	require.NoError(t, assembler.Assemble())
	t.Cleanup(func() { _ = assembler.Shutdown() })

	require.NoError(t, router.listener.Close())

	select {
	case err := <-assembler.Failures():
		require.ErrorContains(t, err, "HTTP server failed")
	case <-time.After(5 * time.Second):
		t.Fatal("the failure of the server was not reported")
	}
}

// Stopping the server waits for a request in progress and is not reported as a failure.
func TestRouterServiceAssembly_FinalizeWaitsForRequests(t *testing.T) {
	config := viper.New()
	config.Set(PortKey, 0)
	router := &RouterServiceAssembly{}
	assembler := system.NewServiceAssembler(system.NoopMonitor{}, config, system.ProductionMode)
	assembler.Register(router)
	handling, release := make(chan struct{}), make(chan struct{})
	require.NoError(t, assembler.Assemble())
	router.router.Get("/slow", func(w http.ResponseWriter, _ *http.Request) {
		close(handling)
		<-release
		_, _ = w.Write([]byte("done"))
	})

	status := make(chan int, 1)
	go func() {
		response, err := http.Get("http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(router.listener.Addr().(*net.TCPAddr).Port)) + "/slow")
		if err != nil {
			status <- 0
			return
		}
		defer response.Body.Close()
		status <- response.StatusCode
	}()
	<-handling
	finalized := make(chan error, 1)
	go func() { finalized <- router.Finalize() }()

	select {
	case <-finalized:
		t.Fatal("the server stopped before the request was finished")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)

	require.NoError(t, <-finalized)
	assert.Equal(t, http.StatusOK, <-status)
	assert.Empty(t, assembler.Failures())
}
