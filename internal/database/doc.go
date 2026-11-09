// Package database owns PostgreSQL pool construction, callback transactions and
// embedded migrations. Open returns a pool owned/closed by its caller. Migration
// helpers clone the caller's pgx configuration into one owned session, preserve
// the historical advisory lock and version/dirty protocol, and never close the
// caller's pool. Cancellation stops between bounded SQL files; it does not prove
// rollback of the active file. Dirty or unresolved outcomes require inspection.
//
// WithTx owns transaction lifetime; callbacks must not retain its Querier. A nil
// callback is not a successful COMMIT. A COMMIT error can have an unknown outcome,
// requiring resolution against the primary using durable domain identity (A02).
// Context cancellation does not prove rollback of an already sent COMMIT.
package database
