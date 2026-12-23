package ipc

import (
	"context"
	"encoding/json"
	"errors"
)

var ErrStreamsUnavailable = errors.New("stream adapter is not configured")

// ErrPageReplaced is returned for a stream whose page was reloaded or replaced: nobody can receive it any more. Work
// that must finish without a viewer drops the data and goes on.
var ErrPageReplaced = errors.New("the page of this stream was replaced")

// PageStream is a stream that belongs to one load of an app page. Browser-mode streams do not implement it.
type PageStream interface {
	PageReplaced() bool
	// OnPageReplaced calls fn once when the page is replaced, at once when it already was. stop withdraws fn.
	OnPageReplaced(fn func()) (stop func())
}

// pageStream finds the PageStream behind wrappers that expose the wrapped stream with UnwrapStream.
func pageStream(stream any) (PageStream, bool) {
	for stream != nil {
		if page, ok := stream.(PageStream); ok {
			return page, true
		}
		wrapper, ok := stream.(interface{ UnwrapStream() any })
		if !ok {
			return nil, false
		}
		stream = wrapper.UnwrapStream()
	}
	return nil, false
}

// PageReplaced reports a stream whose page is gone.
func PageReplaced(stream any) bool {
	page, ok := pageStream(stream)
	return ok && page.PageReplaced()
}

// OnPageReplaced registers fn on a stream that belongs to a page and does nothing for others.
func OnPageReplaced(stream any, fn func()) (stop func()) {
	if page, ok := pageStream(stream); ok {
		return page.OnPageReplaced(fn)
	}
	return func() {}
}

type BinaryStream interface {
	SendBinary(context.Context, []byte) error
	Close() error
}

type JSONStream interface {
	SendJSON(context.Context, json.RawMessage) error
	Close() error
}

type StreamFactory interface {
	OpenBinary(context.Context, ChannelRef) (BinaryStream, error)
	OpenJSON(context.Context, ChannelRef) (JSONStream, error)
}

type StreamFactoryFuncs struct {
	Binary func(context.Context, ChannelRef) (BinaryStream, error)
	JSON   func(context.Context, ChannelRef) (JSONStream, error)
}

func (f StreamFactoryFuncs) OpenBinary(ctx context.Context, channel ChannelRef) (BinaryStream, error) {
	if f.Binary == nil {
		return nil, ErrStreamsUnavailable
	}
	return f.Binary(ctx, channel)
}

func (f StreamFactoryFuncs) OpenJSON(ctx context.Context, channel ChannelRef) (JSONStream, error) {
	if f.JSON == nil {
		return nil, ErrStreamsUnavailable
	}
	return f.JSON(ctx, channel)
}

type TypedJSONStream[T any] struct {
	stream JSONStream
}

func NewTypedJSONStream[T any](stream JSONStream) *TypedJSONStream[T] {
	return &TypedJSONStream[T]{stream: stream}
}

func (s *TypedJSONStream[T]) UnwrapStream() any { return s.stream }

func OpenTypedJSONStream[T any](ctx context.Context, factory StreamFactory, channel ChannelRef) (*TypedJSONStream[T], error) {
	if factory == nil {
		return nil, ErrStreamsUnavailable
	}
	stream, err := factory.OpenJSON(ctx, channel)
	if err != nil {
		return nil, err
	}
	return NewTypedJSONStream[T](stream), nil
}

func (s *TypedJSONStream[T]) Send(ctx context.Context, value T) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.stream.SendJSON(ctx, data)
}

func (s *TypedJSONStream[T]) Close() error {
	return s.stream.Close()
}
