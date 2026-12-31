package api

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore/encstoretest"
)

// The purge of a deleted project is built on the store below the encrypting layer:
// it reads no start of an object, needs no key, and an object with a bad header
// does not stop it. The test builds the purger as the router does, over the
// wrapper that ships.
func TestTheProjectPurgeGetsTheStoreBelowTheEncryptingLayer(t *testing.T) {
	backend := encstoretest.New()
	wrapper, err := encstore.New(backend, encstoretest.NewKeys(), encstore.Options{EncryptWrites: true})
	if err != nil {
		t.Fatal(err)
	}
	project := objectids.ProjectIDFromTestNumber(3)
	// An object of a private bucket that starts like an encrypted one and is not.
	broken, err := storage.NewObjectRef(project.String(), "artifacts-of-a-person", "broken.bin")
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 400)
	copy(data, []byte("EL1\x00garbage"))
	backend.Seed(broken, data)

	purger, err := newProjectContentPurger(RouterConfig{ObjectStore: wrapper})
	if err != nil {
		t.Fatal(err)
	}
	gets := backend.Gets
	// No row is composed here, so the guards say they could not look; the objects
	// of the private bucket go all the same, with no read of any start.
	_ = purger.PurgeProjectContent(context.Background(), project)
	if backend.Gets != gets {
		t.Fatalf("the purge read %d objects; it must only list and delete", backend.Gets-gets)
	}
	if _, ok := backend.Raw(broken); ok {
		t.Fatal("the object with the bad header was not deleted")
	}
}
