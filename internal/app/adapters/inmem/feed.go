package inmem

import (
	"sync/atomic"

	accapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
)

// feedBox holds the ItemFeed in one pointer, so a store's runtime can set
// it while servers already read it.
type feedBox struct{ artapi.ItemFeed }

// itemFeed is the store's ItemFeed slot (SetItemFeed). It lives on the
// store because every item service the runtime builds over the store must
// report to the same feed (item.Store).
type itemFeed struct{ p atomic.Pointer[feedBox] }

// SetItemFeed makes f hear of every client change to an item made through
// this store (artapi.ItemFeed); nil stops it. The runtime sets the
// federation module's once stream delivery is open.
func (s *Store) SetItemFeed(f artapi.ItemFeed) {
	if f == nil {
		s.feed.p.Store(nil)
		return
	}
	s.feed.p.Store(&feedBox{f})
}

// ItemFeed is what SetItemFeed set, nil before it.
func (s *Store) ItemFeed() artapi.ItemFeed {
	if b := s.feed.p.Load(); b != nil {
		return b.ItemFeed
	}
	return nil
}

// identityFeedBox holds the IdentityFeed in one pointer, as feedBox holds
// the ItemFeed.
type identityFeedBox struct{ accapi.IdentityFeed }

// identityFeed is the store's IdentityFeed slot (SetIdentityFeed). It lives
// on the store because the publisher surrounds every root transaction of
// the store, whichever service writes (identitysync.Publisher).
type identityFeed struct {
	p atomic.Pointer[identityFeedBox]
}

// SetIdentityFeed makes f hear of every federable identity change made
// through this store (accapi.IdentityFeed); nil stops it. A transaction
// reports to the feed bound when it began.
func (s *Store) SetIdentityFeed(f accapi.IdentityFeed) {
	if f == nil {
		s.identity.p.Store(nil)
		return
	}
	s.identity.p.Store(&identityFeedBox{f})
}

// IdentityFeed is what SetIdentityFeed set, nil before it.
func (s *Store) IdentityFeed() accapi.IdentityFeed {
	if b := s.identity.p.Load(); b != nil {
		return b.IdentityFeed
	}
	return nil
}
