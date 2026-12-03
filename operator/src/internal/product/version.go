// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package product

import (
	"fmt"

	"k8s.io/apimachinery/pkg/util/version"

	util "github.com/documentdb/documentdb-operator/internal/utils"
)

// VersionPolicy interprets image, catalog and public schema versions without
// imposing admission or reconciliation failure behavior.
type VersionPolicy struct {
	Format ExtensionVersionFormat
}

func (p VersionPolicy) ImageVersion(ref string) string {
	tag := util.ReleaseVersionTag(ref)
	if p.Format != ExtensionVersionSemver {
		return util.ExtractSemver(tag)
	}
	if _, err := version.ParseSemantic(tag); err != nil {
		return ""
	}
	return tag
}

func (p VersionPolicy) SchemaVersion(catalog string) string {
	if p.Format == ExtensionVersionSemver {
		return catalog
	}
	return util.ExtensionVersionToSemver(catalog)
}

func (p VersionPolicy) CatalogVersion(schema string) string {
	if p.Format == ExtensionVersionSemver {
		return schema
	}
	return util.SemverToExtensionVersion(schema)
}

func (p VersionPolicy) CompareSchemaVersions(first, second string) (int, error) {
	return p.CompareCatalogVersions(p.CatalogVersion(first), p.CatalogVersion(second))
}

func (p VersionPolicy) CompareCatalogVersions(first, second string) (int, error) {
	switch p.Format {
	case ExtensionVersionDocumentDB:
		return util.CompareExtensionVersions(first, second)
	case ExtensionVersionSemver:
		a, err := version.ParseSemantic(first)
		if err != nil {
			return 0, err
		}
		b, err := version.ParseSemantic(second)
		if err != nil {
			return 0, err
		}
		if a.LessThan(b) {
			return -1, nil
		}
		if b.LessThan(a) {
			return 1, nil
		}
		return 0, nil
	default:
		return 0, fmt.Errorf("unsupported extension version format %d", p.Format)
	}
}
