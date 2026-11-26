//go:build windows

package graph

// lockAcrossProcesses is a no-op on Windows; the in-process mutex still
// serializes this process's writers.
func lockAcrossProcesses(string) (func(), error) {
	return func() {}, nil
}
