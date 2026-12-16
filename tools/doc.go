// Package tools provides the coding tools of a keel agent: reading,
// writing and editing files, finding files and searching their contents,
// running shell commands and fetching web pages.
//
// The tools use the names and arguments of Claude Code's tools, which
// models know well, and the permission rules of keel name them the same
// way, such as "Edit(src/**)" or "Bash(go test *)".
//
//	Read       a file's lines with line numbers, or an image
//	Write      create or replace a file
//	Edit       replace exact text in a file
//	Glob       find files by name pattern
//	Grep       search file contents with a regular expression
//	Bash       run a shell command, in the foreground or the background
//	BashOutput read the new output of a background command
//	KillShell  stop a background command
//	WebFetch   fetch a web page as text
//
// [Files] returns the five file tools. Every tool implements keel.Scoper,
// so that the permission policy sees the paths, commands and domains a call
// touches. Read, Glob and Grep are read-only and run in parallel.
//
// Write and Edit only change a file the session has read, and refuse to
// overwrite a file that changed on disk since; the session's keel.State
// keeps track of the reads. Edit keeps a file's line endings and byte order
// mark, and when old_string does not match exactly, it accepts a single
// match that differs only in typographic quotes, dashes, spaces or trailing
// whitespace. Glob and Grep skip the .git directory and what .gitignore
// files exclude.
package tools
