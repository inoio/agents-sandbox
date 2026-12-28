package reprovision

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

func TestReadHomeMounts(t *testing.T) {
	const table = "proc /proc proc rw 0 0\nhome /home/dev virtiofs rw 0 0\n\ndamaged\nhost /home/dev/short\n" +
		`host /home/dev/a\040b\011c\012d\134e virtiofs rw 0 0` + "\nhost /home/dev/.pi virtiofs ro 0 0\n"
	fs := msbtest.NewTestFS(map[string][]byte{mountTablePath: []byte(table)})

	got, err := readHomeMounts(&sandboxConfigStore{ctx: t.Context(), fs: fs})

	require.NoError(t, err)
	require.Equal(t, []string{"/home/dev/short", "/home/dev/a b\tc\nd\\e", "/home/dev/.pi"}, got)
}
