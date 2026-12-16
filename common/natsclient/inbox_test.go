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

package natsclient

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateInboxPrefix(t *testing.T) {
	for _, prefix := range []string{"_INBOX", "_INBOX_pmanager", "_INBOX.pmanager", "inbox.default.test-activity-agent"} {
		t.Run("accepts "+prefix, func(t *testing.T) {
			assert.NoError(t, validateInboxPrefix(prefix))
		})
	}

	for _, prefix := range []string{"_INBOX.>", "_INBOX.*", ">", "_INBOX.", "._INBOX", "_INBOX..pmanager", "_INBOX pmanager", "_INBOX\tpmanager"} {
		t.Run("rejects "+prefix, func(t *testing.T) {
			assert.ErrorContains(t, validateInboxPrefix(prefix), InboxPrefixKey)
		})
	}
}

func TestNewNatsClient_InvalidInboxPrefix(t *testing.T) {
	// the prefix is validated before the client connects, so no server is needed
	_, err := NewNatsClient(ClientConfig{URL: "nats://localhost:4222", Bucket: "cfm-bucket", InboxPrefix: "_INBOX.>"})
	require.Error(t, err)
	assert.ErrorContains(t, err, InboxPrefixKey)
}
