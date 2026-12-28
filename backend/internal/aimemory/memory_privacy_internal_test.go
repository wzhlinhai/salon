package aimemory

import (
	"testing"
)

func TestCheckMemoryContentRejectsAlternatePhoneFormats(t *testing.T) {
	for _, content := range []string{
		"顾客电话 １３８００１３８０００",
		"顾客电话 138.0013.8000",
		"顾客电话 138 00138000",
		"顾客电话 138_0013_8000",
	} {
		if err := checkMemoryContent(content); err == nil {
			t.Errorf("alternate-format phone was accepted into memory: %q", content)
		}
	}
}
