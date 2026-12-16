// Package integration tests keel's SQL store against real databases. It is
// a module of its own so that the drivers stay out of keel's dependencies.
// SQLite runs with go test; PostgreSQL and MySQL run with make integration,
// which starts disposable servers.
package integration
