package clients

import (
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv1 "github.com/crossplane/crossplane/apis/v2/core/v2"
	sitev1beta1 "github.com/rossigee/provider-plausible/apis/site/v1beta1"
)

func TestSiteImplementsNamespacedProviderConfigReference(t *testing.T) {
	type namespacedPCReferencer interface {
		GetProviderConfigReference() *xpv1.ProviderConfigReference
	}
	type legacyPCReferencer interface {
		GetProviderConfigReference() *xpv1.Reference
	}

	var mg resource.Managed = &sitev1beta1.Site{}
	if _, ok := mg.(namespacedPCReferencer); !ok {
		t.Fatal("Site must implement GetProviderConfigReference() *ProviderConfigReference")
	}
	if _, ok := mg.(legacyPCReferencer); ok {
		t.Fatal("Site must not implement the legacy cluster-scoped *Reference accessor")
	}
}
