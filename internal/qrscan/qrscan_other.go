//go:build !ios

package qrscan

import "context"

func Scan(context.Context, Labels) Result { return Result{Kind: KindUnsupported} }

func OpenSettings() bool { return false }
