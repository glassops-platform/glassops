package config

import (
	"fmt"
	"math"
)

// Reserve is the floor env create keeps on the Dev Hub.
type Reserve struct {
	// APIRequests is how many daily API requests must stay left. A value above 0 and below 1
	// is a share of the daily cap, rounded up. A value of 1 or more is a whole number of
	// requests. Use Count to turn it into requests.
	APIRequests float64 `yaml:"api_requests" json:"api_requests"`
}

// Count returns the reserve in requests for a daily cap of max. A share is rounded up, so
// the hub's other users never get less than the share.
func (r Reserve) Count(max int) int {
	if r.APIRequests < 1 {
		return int(math.Ceil(float64(max) * r.APIRequests))
	}
	return int(r.APIRequests)
}

// Problem returns what is wrong with the reserve, or "" when APIRequests is a share above 0
// and below 1, or a whole number of requests of 1 or more.
func (r Reserve) Problem() string {
	v := r.APIRequests
	switch {
	case math.IsNaN(v) || math.IsInf(v, 0) || v <= 0:
		return "api_requests must be a share above 0 and below 1, or a whole number of requests of 1 or more"
	case v >= 1 && v != math.Trunc(v):
		return fmt.Sprintf("api_requests %v is not a whole number. Use a share below 1 or a whole count", v)
	}
	return ""
}
