// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package core

import "github.com/documentdb/documentdb-operator/internal/product"

// SharedAPIAdapter and the backup adapters bind the existing shared API to a
// definition, without requiring another API, adapter or controller implementation.
type (
	ProductDefinition               = product.Definition
	ProductResourceAPI              = product.ResourceAPI
	SharedAPIAdapter                = product.DocumentDBAdapter
	SharedAPIBackupAdapter          = product.DocumentDBBackupAdapter
	SharedAPIScheduledBackupAdapter = product.DocumentDBScheduledBackupAdapter
)

func LoadProductDefinition(path string) (*ProductDefinition, error) {
	return product.LoadDefinition(path)
}
