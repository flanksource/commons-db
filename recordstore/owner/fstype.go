package owner

import "github.com/flanksource/commons-db/localowner"

func NetworkFilesystem(name string) bool       { return localowner.NetworkFilesystem(name) }
func RefuseNetworkFilesystem(dir string) error { return localowner.RefuseNetworkFilesystem(dir) }
