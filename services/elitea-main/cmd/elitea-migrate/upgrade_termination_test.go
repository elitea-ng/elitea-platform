package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The note of a stopped upgrade goes to the termination message of the pod, so
// "kubectl describe pod" shows it. Outside a pod there is no such file, and none
// is made.
func TestTheNoteGoesToTheTerminationMessageOnlyWhereThereIsOne(t *testing.T) {
	saved := terminationLogPath
	t.Cleanup(func() { terminationLogPath = saved })

	dir := t.TempDir()
	terminationLogPath = dir + "/absent"
	writeTerminationMessage("THE UPGRADE HAS STOPPED")
	_, err := os.Stat(terminationLogPath)
	require.True(t, os.IsNotExist(err), "no file is made outside a pod")

	terminationLogPath = dir + "/termination-log"
	require.NoError(t, os.WriteFile(terminationLogPath, []byte("old"), 0o600))
	writeTerminationMessage("THE UPGRADE HAS STOPPED")
	got, err := os.ReadFile(terminationLogPath)
	require.NoError(t, err)
	require.Equal(t, "THE UPGRADE HAS STOPPED", string(got))

	writeTerminationMessage(strings.Repeat("x", 9000))
	got, err = os.ReadFile(terminationLogPath)
	require.NoError(t, err)
	require.Len(t, got, 4000)
}
