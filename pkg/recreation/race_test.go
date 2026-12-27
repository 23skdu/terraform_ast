package recreation

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/goleak"
)

func TestProviderSchemasAndRegistry_ConcurrentStress(t *testing.T) {
	defer goleak.VerifyNone(t)

	ps := GetBuiltinProviderSchema("aws")
	reg := NewDynamicHazardRegistry(ps)

	const workers = 16
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				desc := ps.ExtractForceNewDescriptors()
				assert.NotEmpty(t, desc)
				key := fmt.Sprintf("custom_res_%d.attr_%d", id, j)
				reg.Register(key, HazardDescriptor{Resource: "custom", Impact: "recreate", Remediation: "keep"})
				reg.MergeDescriptors(map[string]HazardDescriptor{key: {Resource: "custom", Impact: "recreate"}})
				_, _ = reg.Lookup(key)
				_, _, _ = reg.LookupHazard("aws_eks_cluster.main.name")
			}
		}(i)
	}
	wg.Wait()
}
