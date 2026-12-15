package database

import (
	"fmt"
	"regexp"
	"strings"
)

var containerNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

// CacheFlushArgs builds a docker exec that runs FLUSHALL.
// Redis, KeyDB, and Dragonfly speak the Redis protocol. The password is passed
// as REDISCLI_AUTH so it is not a redis-cli argument.
func CacheFlushArgs(engine, container, password string) ([]string, error) {
	var bin string
	switch engine {
	case "redis", "dragonfly":
		bin = "redis-cli"
	case "keydb":
		bin = "keydb-cli"
	default:
		return nil, fmt.Errorf("cache flush is only available for redis, keydb, and dragonfly")
	}
	// The container is a positional docker exec argument; a leading dash
	// would be parsed as a docker flag instead of a container name.
	if !containerNameRE.MatchString(container) {
		return nil, fmt.Errorf("container required")
	}
	if strings.ContainsRune(password, 0) {
		return nil, fmt.Errorf("password must not contain NUL")
	}
	args := []string{"docker", "exec"}
	if password != "" {
		args = append(args, "-e", "REDISCLI_AUTH="+password)
	}
	args = append(args, container, bin, "FLUSHALL")
	return args, nil
}
