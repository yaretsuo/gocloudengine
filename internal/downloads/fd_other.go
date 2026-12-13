//go:build !linux

package downloads

// Production is Linux. Fail closed without a verified descriptor budget.
func archiveFDHeadroom() bool { return false }
