package docker

import (
	"bytes"
	"encoding/csv"
)

func mountSpec(dir string) string {
	var b bytes.Buffer
	writer := csv.NewWriter(&b)
	_ = writer.Write([]string{"type=bind", "src=" + dir, "dst=/workspace", "bind-recursive=disabled"})
	writer.Flush()
	return b.String()[:b.Len()-1]
}
