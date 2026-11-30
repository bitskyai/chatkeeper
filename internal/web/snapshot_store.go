package web

import (
	"database/sql"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi/pluginapitest"
)

// newFactStore returns where plugins keep what they learned about a
// workspace. Until the stored table exists it is kept in memory.
func newFactStore(*sql.DB) pluginapi.FactStore { return pluginapitest.NewMemFacts() }
