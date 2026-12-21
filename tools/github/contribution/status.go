package contribution

import (
	"fmt"
	"io"
)

// Status writes one line to the supplied output. Without an output it does nothing.
func Status(out ...io.Writer) func(string, ...any) {
	return func(format string, args ...any) {
		if len(out) != 0 && out[0] != nil {
			_, _ = fmt.Fprintf(out[0], format+"\n", args...)
		}
	}
}
