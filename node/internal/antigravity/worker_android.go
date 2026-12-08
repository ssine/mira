//go:build android

package antigravity

import (
	"context"
	"errors"
	"io"
)

func RunWorker(context.Context, io.Reader, io.Writer) error {
	return errors.New("Antigravity is unsupported on Android")
}
