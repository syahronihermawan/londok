//go:build !linux

package procstat

import "github.com/syahronihermawan/londok/internal/domain"

// Sampler reports ErrUnsupported on this platform.
type Sampler struct{}

// New returns a sampler.
func New() *Sampler { return &Sampler{} }

// Sample reports ErrUnsupported.
func (s *Sampler) Sample([]int) (map[int]domain.ResourceUsage, error) { return nil, ErrUnsupported }
