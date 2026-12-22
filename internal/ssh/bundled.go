package ssh

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/durable"
	"github.com/Hello-CTF/NexTerm/internal/helperbundle"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// bundledSource unpacks a helper carried inside the app and puts it through the checks of a packaged helper.
func (r *Resolver) bundledSource(name string, inspect func(string) (UploadSource, error)) (*UploadSource, error) {
	path, sha256, err := r.Bundled.Helper(name)
	if err != nil {
		return nil, bundledHelperError(err)
	}
	source, err := r.packagedSource(path, inspect)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(source.Digest, sha256) {
		return nil, fmt.Errorf("%w: %w: unpacked helper digest %s does not match the app's %s", durable.ErrUnavailable, ErrDigestMismatch, source.Digest, sha256)
	}
	return source, nil
}

// bundleError shows only its message, which the interface translates as a whole; the kinds are for errors.Is.
type bundleError struct {
	message error
	kinds   []error
}

func (e *bundleError) Error() string   { return e.message.Error() }
func (e *bundleError) Unwrap() []error { return append([]error{e.message}, e.kinds...) }

func bundledHelperError(err error) error {
	switch {
	case errors.Is(err, helperbundle.ErrMissing), errors.Is(err, helperbundle.ErrNotIncluded):
		return &bundleError{
			message: msg.New("This build of the app does not include the persistent terminal component for this host"),
			kinds:   []error{err, durable.ErrUnavailable, ErrHelperNotFound},
		}
	case errors.Is(err, helperbundle.ErrCorrupt):
		return &bundleError{
			message: msg.Errorf("The persistent terminal component inside the app is damaged. Reinstall the app (%w)", err),
			kinds:   []error{durable.ErrUnavailable, ErrTrust},
		}
	}
	return &bundleError{
		message: msg.Errorf("Failed to unpack the persistent terminal component: %w", err),
		kinds:   []error{durable.ErrUnavailable},
	}
}
