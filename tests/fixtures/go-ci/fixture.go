package fixture

import "os"

func Environment() string { return os.Getenv("GO_CI_FIXTURE") }
