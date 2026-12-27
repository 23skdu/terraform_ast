package version

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestString(t *testing.T) {
	v := String()
	assert.NotEmpty(t, v)
	assert.False(t, strings.HasPrefix(v, "v"), "version must not carry a v prefix: %q", v)
	assert.Equal(t, Version, v)
}
