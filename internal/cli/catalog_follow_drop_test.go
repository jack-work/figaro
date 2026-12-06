package cli

import (
	"context"
	"testing"
)

// The catalog follow attaches again after every reconnect, and by then the
// session may have dropped its daemon client on a failed probe. Over wss a
// cut connection made that race common and the pager died on a nil client.
func TestTheCatalogAttachAfterTheClientWasDroppedDoesNotPanic(t *testing.T) {
	in := &interactiveInput{mu: new(renderLock)}
	in.dropAngelus()
	if in.attachCatalog(context.Background()) {
		t.Fatal("attached with no daemon to dial")
	}
}
