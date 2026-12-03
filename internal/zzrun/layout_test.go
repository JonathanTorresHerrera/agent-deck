package zzrun

import "testing"

// TestShardLayoutCoversEveryBreakOnce checks the shard layout without running
// a break: every break of every group is in exactly one chunk.
func TestShardLayoutCoversEveryBreakOnce(t *testing.T) { checkShards(t) }
