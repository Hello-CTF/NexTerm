package vault

type Protector interface {
	Protect(data []byte) ([]byte, error)
	Unprotect(envelope []byte) ([]byte, error)
}

type systemProtector struct{}

func (systemProtector) Protect(data []byte) ([]byte, error) {
	return systemProtect(data)
}

func (systemProtector) Unprotect(envelope []byte) ([]byte, error) {
	return systemUnprotect(envelope)
}

// envelopeDiscarder is optionally implemented by a Protector whose Protect stores the key
// outside the database; Discard releases the entry behind an envelope that was never persisted.
type envelopeDiscarder interface {
	Discard(envelope []byte) error
}

func (systemProtector) Discard(envelope []byte) error {
	return systemDiscard(envelope)
}
