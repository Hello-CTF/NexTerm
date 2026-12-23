package sync

import (
	"context"
	"crypto/subtle"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// remoteSession is a signed-in session with the linked server account.
type remoteSession struct {
	key            string
	userID         string
	client         *remoteClient
	credentialHash string
	accountProtocol
}

// accountProtocol is the part of a session that depends on how the account protects its objects. Rounds, comparisons and
// repairs go through it and never see a key. Ids are object ids as this device knows them. A changed server answers
// push and remove with errHeadMismatch; an encrypted account may answer every method that way.
type accountProtocol interface {
	// verify proves that this session may read and write the account. After an error nothing may be read or written.
	verify(ctx context.Context, config RemoteConfig, session *remoteSession) error
	// list returns every object of the account, or Unchanged when the server is still at knownHead.
	list(ctx context.Context, knownHead string) (*IDsResponse, error)
	// listedID is the id under which list reports the object while this device has not opened it yet.
	listedID(id string) string
	pull(ctx context.Context, sinceSeq int64, ids []string, maxBytes int64) (*PullResponse, error)
	push(ctx context.Context, knownHead string, objects []WireObject) (*PushResponse, error)
	remove(ctx context.Context, knownHead, id, blobHash string) (*DeleteResponse, error)
	// revision names the verified state of an encrypted account; it is empty for an ordinary one.
	revision() string
	// position is what wait compares with the server.
	position(cursor syncCursor) string
	wait(ctx context.Context, known string) (current string, changed bool, err error)
	// seal encrypts an object. compress allows the compressed transcript format.
	seal(id string, object localObject, compress bool) ([]byte, error)
	open(object WireObjectSeq) (openedObject, error)
	// credentialKey keys the digests that bind a session to its link and a comparison to its session.
	credentialKey() []byte
	persist(saved *persistedSession)
	wipe()
}

// openedObject is a decrypted object.
type openedObject struct {
	// id is the object's own id, which differs from the listed one the first time an encrypted object is opened.
	id        string
	kind      string
	plaintext []byte
	// retired marks an object of a kind this build no longer reads.
	retired bool
	// unknown marks an object that a newer version wrote; it is authentic and must be left alone.
	unknown bool
}

// ordinaryAccount is an account whose data key the login password opens.
type ordinaryAccount struct {
	engine       *Engine
	client       *remoteClient
	dek          []byte
	envelopeHash string
}

// verify prevents an old in-memory or persisted DEK from writing new cloud state
// after the account envelope changes. Unwrapping is needed only for a changed envelope.
func (a *ordinaryAccount) verify(ctx context.Context, config RemoteConfig, session *remoteSession) error {
	if a.engine.native {
		// The records can change under a cached session, also through another process.
		records, err := a.engine.loadE2EERecords(ctx)
		if err != nil {
			return err
		}
		if records.bar(e2eeLink(config), session.userID, false) != "" {
			return a.engine.replaceSession(ctx, config, session)
		}
	}
	envelopes, err := a.client.dekEnvelopes(ctx)
	if err != nil {
		return a.engine.encryptedMeanwhile(ctx, config, session, err)
	}
	currentHash := dekEnvelopeHash(envelopes)
	if a.envelopeHash == currentHash {
		return nil
	}
	currentDEK, err := vault.UnwrapUserDEK(config.Password, envelopes.DEKEnvelope, envelopes.KDFSalt, envelopes.KDFParams)
	if err != nil {
		return err
	}
	matches := subtle.ConstantTimeCompare(currentDEK, a.dek) == 1
	clear(currentDEK)
	if !matches {
		return ipc.NewError(ipc.CodeForbidden, msg.T("The account data key has changed. Reconnect the sync account."))
	}
	a.envelopeHash = currentHash
	a.engine.persistSession(ctx, config, session)
	return nil
}

func (a *ordinaryAccount) list(ctx context.Context, knownHead string) (*IDsResponse, error) {
	return a.client.ids(ctx, knownHead)
}

func (a *ordinaryAccount) pull(ctx context.Context, sinceSeq int64, ids []string, maxBytes int64) (*PullResponse, error) {
	return a.client.pull(ctx, sinceSeq, ids, maxBytes)
}

func (a *ordinaryAccount) push(ctx context.Context, knownHead string, objects []WireObject) (*PushResponse, error) {
	return a.client.push(ctx, knownHead, objects)
}

func (a *ordinaryAccount) remove(ctx context.Context, knownHead, id, blobHash string) (*DeleteResponse, error) {
	return a.client.deleteObject(ctx, knownHead, id, blobHash)
}

func (a *ordinaryAccount) listedID(id string) string { return id }

func (a *ordinaryAccount) revision() string { return "" }

func (a *ordinaryAccount) position(cursor syncCursor) string { return cursor.Head }

func (a *ordinaryAccount) wait(ctx context.Context, known string) (string, bool, error) {
	response, err := a.client.wait(ctx, known)
	if err != nil {
		return "", false, err
	}
	return response.Head, response.Changed, nil
}

func (a *ordinaryAccount) seal(id string, object localObject, compress bool) ([]byte, error) {
	if compress {
		return sealObjectWire(a.dek, object.plaintext, id, object.kind)
	}
	return sealObject(a.dek, object.plaintext, id, object.kind)
}

func (a *ordinaryAccount) open(object WireObjectSeq) (openedObject, error) {
	kind, plaintext, err := tryOpenObject(a.dek, object.Blob, object.ID)
	if err != nil {
		if kind, plaintext, ok := openRetired(a.dek, object.Blob, object.ID); ok {
			return openedObject{id: object.ID, kind: kind, plaintext: plaintext, retired: true}, nil
		}
	}
	return openedObject{id: object.ID, kind: kind, plaintext: plaintext}, err
}

func (a *ordinaryAccount) credentialKey() []byte { return a.dek }

func (a *ordinaryAccount) persist(saved *persistedSession) {
	saved.DEK, saved.EnvelopeHash = a.dek, a.envelopeHash
}

func (a *ordinaryAccount) wipe() { clear(a.dek) }
