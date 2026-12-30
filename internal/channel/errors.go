package channel

import "errors"

// ErrPassiveReplyRejected signals that the platform rejected a passive reply
// (expired/unknown msg_id, event_id already used, reply count exhausted).
// Dispatcher reacts by falling back to another anchor or an active push.
var ErrPassiveReplyRejected = errors.New("passive reply rejected")

// ErrRateLimited signals platform throttling.
var ErrRateLimited = errors.New("rate limited")

// ErrUnsupported signals the adapter does not support the outbound.
var ErrUnsupported = errors.New("unsupported outbound")
