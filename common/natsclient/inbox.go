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
	"fmt"
	"strings"
)

// InboxPrefixKey configures the subject prefix of the reply subjects (inboxes) of the connection, relative to the
// component's configuration prefix. With the standard environment variable mapping it translates to e.g.
// PM_NATS_INBOXPREFIX for the Provision Manager.
//
// The replies to the requests of a client, e.g. key-value reads and the messages it fetches from a consumer, are
// delivered to its inboxes. Without a prefix all clients share "_INBOX.>", so every user that may subscribe to it can
// read the replies of all others. A prefix of its own, e.g. "_INBOX_pmanager", lets the permissions of the NATS user
// allow subscriptions to "_INBOX_pmanager.>" only, see docs/developer/nats/README.md.
const InboxPrefixKey = "nats.inboxPrefix"

// validateInboxPrefix checks that the prefix is a literal subject: one or more non-empty tokens separated by ".",
// without wildcards and whitespace.
func validateInboxPrefix(prefix string) error {
	if strings.ContainsAny(prefix, "*> \t\r\n") {
		return fmt.Errorf("invalid %s %q: it must not contain wildcards or whitespace", InboxPrefixKey, prefix)
	}
	for _, token := range strings.Split(prefix, ".") {
		if token == "" {
			return fmt.Errorf("invalid %s %q: it must not start or end with '.' or contain empty tokens", InboxPrefixKey, prefix)
		}
	}
	return nil
}
