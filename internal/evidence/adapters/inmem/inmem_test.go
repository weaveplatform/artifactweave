package inmem_test

import (
	"testing"

	evinmem "github.com/weaveplatform/artifactweave/internal/evidence/adapters/inmem"
	evstoretest "github.com/weaveplatform/artifactweave/internal/evidence/adapters/storetest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

func TestUnitContract(t *testing.T) {
	evstoretest.Run(t, func(*testing.T) port.Store { return evinmem.New(memtx.New()) })
}
