package factory

import (
	"io"
	"log"
)

// The standard logger is global: these wrap it so tests can read what the engine logged.
func logOut() io.Writer  { return log.Writer() }
func logSet(w io.Writer) { log.SetOutput(w) }
