package engine

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
)

// Class is a resource class's reservation while a task is active.
type Class struct {
	CPU    int `json:"cpu"`
	MemMiB int `json:"mem_mib"`
}

// Classes are the resource classes a job can ask for.
var Classes = map[string]Class{
	"small":  {CPU: 1, MemMiB: 1024},
	"medium": {CPU: 2, MemMiB: 2048},
	"large":  {CPU: 4, MemMiB: 4096},
}

// ClassOf returns a task's class; unknown or empty means small.
func ClassOf(name string) Class {
	if c, ok := Classes[name]; ok {
		return c
	}
	return Classes["small"]
}

// loadOrCreateSecret reads a local secret file, creating a random one.
func loadOrCreateSecret(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		return strings.TrimSpace(string(b)), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	r := make([]byte, 24)
	rand.Read(r)
	s := "pfwh_" + hex.EncodeToString(r)
	return s, os.WriteFile(path, []byte(s+"\n"), 0o600)
}
