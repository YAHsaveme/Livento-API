// Package testsource reads production declaration groups for source contract tests.
package testsource

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
)

// ReadGroup includes the original file and its decomposed sibling declarations,
// never test files (which themselves contain the expected assertion strings).
func ReadGroup(path string) ([]byte, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	files, err := filepath.Glob(strings.TrimSuffix(path, ".go") + "_*.go")
	if err != nil {
		return nil, err
	}
	var result bytes.Buffer
	result.Write(content)
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		result.WriteByte('\n')
		result.Write(data)
	}
	return result.Bytes(), nil
}
