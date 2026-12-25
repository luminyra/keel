package tools

import "github.com/luminyra/keel/internal/lines"

// Output limits shared by the file tools.
const (
	// maxOutputBytes caps the text a tool returns to the model.
	maxOutputBytes = lines.MaxBytes
	// maxLineBytes caps one line of file content.
	maxLineBytes = 2000
)
