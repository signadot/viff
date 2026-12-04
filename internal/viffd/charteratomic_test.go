package viffd

import (
	"io"
	"strings"
	"testing"
)

// postCharterFile posts several charters — `---` documents, a directory's worth — as one
// request, which is what a client does and what installAt's single-document helper cannot
// express.
func postCharterFile(t *testing.T, base, file string) (int, string) {
	t.Helper()
	resp, err := httpPost(base+"/charter", "application/tony", strings.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(body))
}
