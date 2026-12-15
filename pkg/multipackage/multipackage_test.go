package multipackage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadEnvironmentVariables(t *testing.T) {
	t.Setenv("DPM_TEST_SDK", "3.4.11")
	t.Setenv("DPM_TEST_PACKAGE", "interfaces with spaces")
	filename := filepath.Join(t.TempDir(), "multi-package.yaml")
	contents := []byte("sdk-version: ${DPM_TEST_SDK}\npackages:\n- ./${DPM_TEST_PACKAGE}\n- ./main\n")
	require.NoError(t, os.WriteFile(filename, contents, 0600))
	got, err := Read(filename)
	require.NoError(t, err)
	require.Equal(t, "3.4.11", got.SdkVersion)
	require.Equal(t, []string{"./interfaces with spaces", "./main"}, got.Packages)
	require.Equal(t, filename, got.AbsolutePath)
	after, err := os.ReadFile(filename)
	require.NoError(t, err)
	require.Equal(t, contents, after)
}

func TestReadMissingEnvironmentVariable(t *testing.T) {
	const key = "DPM_TEST_UNDEFINED_MULTIPACKAGE"
	old, present := os.LookupEnv(key)
	require.NoError(t, os.Unsetenv(key))
	t.Cleanup(func() {
		if present {
			_ = os.Setenv(key, old)
		}
	})
	_, err := ReadFromContents([]byte("sdk-version: ${"+key+"}\n"), "multi-package.yaml")
	require.ErrorContains(t, err, "environment variables used in multi-package.yaml are not set")
	require.ErrorContains(t, err, key)
}

func TestReadEmptyEnvironmentVariable(t *testing.T) {
	t.Setenv("DPM_TEST_EMPTY", "")
	got, err := ReadFromContents([]byte("packages: [\"${DPM_TEST_EMPTY}main\"]\n"), "multi-package.yaml")
	require.NoError(t, err)
	require.Equal(t, []string{"main"}, got.Packages)
}

func TestReadLiteralConfiguration(t *testing.T) {
	got, err := ReadFromContents([]byte("sdk-version: 3.4.11\npackages: [./main, ./test]\n"), "multi-package.yaml")
	require.NoError(t, err)
	require.Equal(t, "3.4.11", got.SdkVersion)
	require.Equal(t, []string{"./main", "./test"}, got.Packages)
}

func TestReadEnvironmentVariablesKeepsStrictParsing(t *testing.T) {
	t.Setenv("DPM_TEST_SDK", "3.4.11")
	_, err := ReadFromContents([]byte("sdk-version: ${DPM_TEST_SDK}\nunknown-field: true\n"), "multi-package.yaml")
	require.Error(t, err)
}
