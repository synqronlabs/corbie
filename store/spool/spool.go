// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package spool stores accepted messages in the SPOOL bucket, a JetStream object store
// (docs/design/delivery.md, "The spool").
//
// mta and submission write each accepted message once, streamed from the scratch file it was
// received into; edge agents, archive, and rawmessage read it, streamed to a writer, so no message
// is ever held whole in memory. Keys are spool keys (objectkey.SpoolKey), never request input.
// Objects leave through the bucket's maximum age; nothing deletes them.
package spool

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"corbie.sh/store/objectkey"
)

// Bucket is the object store that holds accepted messages.
const Bucket = "SPOOL"

const (
	streamName            = "OBJ_" + Bucket
	metadataSubjectPrefix = "$O." + Bucket + ".M."
)

// ErrFull reports that the spool's byte budget is spent. The write is refused, never stored by
// discarding older messages; the accept path answers with a temporary failure.
var ErrFull = errors.New("spool: byte budget exhausted")

// ErrNotFound reports that no message is stored under a key, or that it has expired.
var ErrNotFound = errors.New("spool: message not found")

// BucketConfig sizes the bucket. Both budgets are required: the retention must outlast the
// longest task lifetime and the download window, and the byte budget bounds how long a lost
// replica takes to rebuild (docs/design/delivery.md, "The spool").
type BucketConfig struct {
	MaxAge   time.Duration
	MaxBytes int64
	// Replicas is 1 on a single bus node, else 3.
	Replicas int
}

func (c BucketConfig) validate() error {
	switch {
	case c.MaxAge <= 0:
		return errors.New("spool: MaxAge must be positive")
	case c.MaxBytes <= 0:
		return errors.New("spool: MaxBytes must be positive")
	case c.Replicas != 1 && c.Replicas != 3:
		return fmt.Errorf("spool: Replicas must be 1 or 3, got %d", c.Replicas)
	}
	return nil
}

// CreateBucket creates the bucket, or updates its budgets when it exists. It is run by the bus
// bootstrap, never on the accept path.
func CreateBucket(ctx context.Context, js jetstream.JetStream, cfg BucketConfig) error {
	if err := cfg.validate(); err != nil {
		return err
	}
	_, err := js.CreateOrUpdateObjectStore(ctx, jetstream.ObjectStoreConfig{
		Bucket:      Bucket,
		Description: "Accepted messages until they expire",
		TTL:         cfg.MaxAge,
		MaxBytes:    cfg.MaxBytes,
		Storage:     jetstream.FileStorage,
		Replicas:    cfg.Replicas,
	})
	if err != nil {
		return fmt.Errorf("spool: create bucket: %w", err)
	}
	return nil
}

// Spool reads and writes messages in the bucket.
type Spool struct {
	js         jetstream.JetStream
	store      jetstream.ObjectStore
	apiPrefix  string
	apiTimeout time.Duration
}

// Open binds to the existing bucket; it never creates it.
func Open(ctx context.Context, js jetstream.JetStream) (*Spool, error) {
	store, err := js.ObjectStore(ctx, Bucket)
	if err != nil {
		return nil, fmt.Errorf("spool: open bucket: %w", err)
	}
	opts := js.Options()
	timeout := opts.DefaultTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &Spool{js: js, store: store, apiPrefix: jetStreamAPIPrefix(opts), apiTimeout: timeout}, nil
}

// jetStreamAPIPrefix mirrors how nats.go chooses the JetStream API prefix, including a domain
// configured with NewWithDomain.
func jetStreamAPIPrefix(opts jetstream.JetStreamOptions) string {
	if opts.APIPrefix != "" {
		if strings.HasSuffix(opts.APIPrefix, ".") {
			return opts.APIPrefix
		}
		return opts.APIPrefix + "."
	}
	if opts.Domain != "" {
		return "$JS." + opts.Domain + ".API."
	}
	return jetstream.DefaultAPIPrefix
}

// Object describes a stored message.
type Object struct {
	Key    string
	Size   int64
	SHA256 []byte
}

// Put stores the message r reads under key, streaming it in chunks, and returns its size and
// digest. It replaces an object stored under the same key.
func (s *Spool) Put(ctx context.Context, key string, r io.Reader) (Object, error) {
	if err := objectkey.ValidateSpoolKey(key); err != nil {
		return Object{}, fmt.Errorf("spool: %w", err)
	}
	info, err := s.store.Put(ctx, jetstream.ObjectMeta{Name: key}, r)
	if err != nil {
		if isFull(err) {
			return Object{}, fmt.Errorf("%w: put %s: %w", ErrFull, key, err)
		}
		return Object{}, fmt.Errorf("spool: put %s: %w", key, err)
	}
	return objectOf(info)
}

// PutFile stores the file at path under key.
func (s *Spool) PutFile(ctx context.Context, key, path string) (Object, error) {
	f, err := os.Open(path) //nolint:gosec // path is the accept path's own scratch file, never request input.
	if err != nil {
		return Object{}, fmt.Errorf("spool: open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	return s.Put(ctx, key, f)
}

// readWindow is how many chunks a read holds at once. The object store writes 128 KiB chunks, so
// a read buffers at most about 1 MiB whatever the message's size. nats.go's ObjectStore.Get reads
// through a push consumer, which buffers up to 64 MiB per read; an edge agent reads one message
// per concurrent delivery, so Get pulls the chunks itself through an ordered consumer, the
// object store's own read path (docs/design/delivery.md, "Agent permissions").
const readWindow = 8

// Get streams the message stored under key to w and returns its description. The size and digest
// are checked after the last chunk: a corrupt object returns an error after w has received its
// bytes, so a caller that must not pass on a corrupt message writes to a buffer or a file it
// discards on error.
func (s *Spool) Get(ctx context.Context, key string, w io.Writer) (Object, error) {
	info, want, err := s.info(ctx, key)
	if err != nil {
		return Object{}, err
	}
	h := sha256.New()
	n, err := s.readChunks(ctx, info, io.MultiWriter(w, h))
	if err != nil {
		return Object{}, fmt.Errorf("spool: read %s: %w", key, err)
	}
	if n != want.Size || !bytes.Equal(h.Sum(nil), want.SHA256) {
		return Object{}, fmt.Errorf("spool: read %s: %w", key, jetstream.ErrDigestMismatch)
	}
	return want, nil
}

// Stat returns the description of the message stored under key, its size and digest as stored,
// without reading it. A missing message is ErrNotFound.
func (s *Spool) Stat(ctx context.Context, key string) (Object, error) {
	_, object, err := s.info(ctx, key)
	return object, err
}

// info looks up the object stored under key, which must be a spool key.
func (s *Spool) info(ctx context.Context, key string) (*jetstream.ObjectInfo, Object, error) {
	if err := objectkey.ValidateSpoolKey(key); err != nil {
		return nil, Object{}, fmt.Errorf("spool: %w", err)
	}
	info, err := s.metadata(ctx, key)
	if err != nil {
		if errors.Is(err, jetstream.ErrObjectNotFound) {
			return nil, Object{}, fmt.Errorf("%w: %s", ErrNotFound, key)
		}
		return nil, Object{}, fmt.Errorf("spool: get %s: %w", key, err)
	}
	object, err := objectOf(info)
	if err != nil {
		return nil, Object{}, err
	}
	return info, object, nil
}

// metadata looks up the object metadata through the stream leader's message-get API. Direct get
// can be answered by a non-leader replica from its local store; during a large put a lagging
// follower can report not found for metadata the leader already committed.
func (s *Spool) metadata(ctx context.Context, key string) (*jetstream.ObjectInfo, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.apiTimeout)
		defer cancel()
	}
	req, err := json.Marshal(streamMsgGetRequest{LastFor: metadataSubject(key)})
	if err != nil {
		return nil, fmt.Errorf("encode metadata request: %w", err)
	}
	subject := s.apiPrefix + "STREAM.MSG.GET." + streamName
	msg, err := s.js.Conn().RequestWithContext(ctx, subject, req)
	if err != nil {
		return nil, err
	}
	var resp streamMsgGetResponse
	if err := json.Unmarshal(msg.Data, &resp); err != nil {
		return nil, fmt.Errorf("decode metadata response: %w", err)
	}
	if err := metadataAPIError(resp.Error); err != nil {
		return nil, err
	}
	if resp.Message == nil {
		return nil, jetstream.ErrInvalidJetStreamResponse
	}
	var info jetstream.ObjectInfo
	if err := json.Unmarshal(resp.Message.Data, &info); err != nil {
		return nil, jetstream.ErrBadObjectMeta
	}
	if info.Deleted {
		return nil, jetstream.ErrObjectNotFound
	}
	info.ModTime = resp.Message.Time
	return &info, nil
}

type streamMsgGetRequest struct {
	LastFor string `json:"last_by_subj"`
}

type streamMsgGetResponse struct {
	Error   *jetstream.APIError `json:"error,omitempty"`
	Message *streamMessage      `json:"message,omitempty"`
}

type streamMessage struct {
	Data []byte    `json:"data"`
	Time time.Time `json:"time"`
}

func metadataAPIError(apiErr *jetstream.APIError) error {
	if apiErr == nil {
		return nil
	}
	switch apiErr.ErrorCode {
	case jetstream.JSErrCodeMessageNotFound:
		return jetstream.ErrObjectNotFound
	case jetstream.JSErrCodeStreamNotFound:
		return jetstream.ErrBucketNotFound
	default:
		return apiErr
	}
}

func metadataSubject(key string) string {
	return metadataSubjectPrefix + base64.URLEncoding.EncodeToString([]byte(key))
}

// readChunks copies the object's chunks to w in order, holding at most readWindow at a time.
func (s *Spool) readChunks(ctx context.Context, info *jetstream.ObjectInfo, w io.Writer) (int64, error) {
	if info.Chunks == 0 {
		return 0, nil
	}
	consumer, err := s.js.OrderedConsumer(ctx, streamName, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{"$O." + Bucket + ".C." + info.NUID},
	})
	if err != nil {
		return 0, err
	}
	msgs, err := consumer.Messages(jetstream.PullMaxMessages(readWindow))
	if err != nil {
		return 0, err
	}
	defer msgs.Stop()
	stop := context.AfterFunc(ctx, msgs.Stop)
	defer stop()

	var total int64
	for range info.Chunks {
		msg, err := msgs.Next()
		if err != nil {
			if ctx.Err() != nil {
				return total, ctx.Err()
			}
			return total, err
		}
		n, err := w.Write(msg.Data())
		total += int64(n)
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func objectOf(info *jetstream.ObjectInfo) (Object, error) {
	digest, err := parseDigest(info.Digest)
	if err != nil {
		return Object{}, fmt.Errorf("spool: %s: %w", info.Name, err)
	}
	return Object{Key: info.Name, Size: int64(info.Size), SHA256: digest}, nil //nolint:gosec // an object's size is far below 2^63.
}

// parseDigest reads the object store's "SHA-256=<base64url>" digest.
func parseDigest(value string) ([]byte, error) {
	encoded, ok := strings.CutPrefix(value, "SHA-256=")
	if !ok {
		return nil, fmt.Errorf("unexpected digest %q", value)
	}
	digest, err := base64.URLEncoding.DecodeString(encoded)
	if err != nil || len(digest) != 32 {
		return nil, fmt.Errorf("unexpected digest %q", value)
	}
	return digest, nil
}

// isFull reports whether a write failed because the stream's byte budget is spent.
func isFull(err error) bool {
	return strings.Contains(err.Error(), "maximum bytes exceeded")
}
