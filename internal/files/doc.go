// Package files owns owner-scoped file/folder metadata, pagination and the A02
// upload journal. Mutations preserve the owner-first lock order and B3 budgets;
// a transaction error alone never authorizes deleting published content.
//
// Download acquires metadata and storage under the supplied context. A successful
// result transfers Body ownership to the caller, which must close it after the
// complete HTTP response, including HEAD/Range/errors. Acquisition cancellation
// does not revoke the reader (storage.Storage.Open). Network transfer deadlines
// are applied by httpx separately from the metadata deadline.
package files
