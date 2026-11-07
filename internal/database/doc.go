// Package database owns PostgreSQL pool construction, callback transactions and
// embedded migrations. Open returns a pool owned/closed by its caller. Migration
// helpers use a separate pool and must not close the caller's pool (B1 contract).
//
// WithTx owns transaction lifetime; callbacks must not retain its Querier. A nil
// callback is not a successful COMMIT. A COMMIT error can have an unknown outcome,
// requiring resolution against the primary using durable domain identity (A02).
// Context cancellation does not prove rollback of an already sent COMMIT.
package database
