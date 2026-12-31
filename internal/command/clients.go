package command

import (
	auditv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/audit/v1/auditv1connect"
	baremetalv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/baremetal/v1/baremetalv1connect"
	catalogv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/catalog/v1/catalogv1connect"
	computev1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/compute/v1/computev1connect"
	healthv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/health/v1/healthv1connect"
	invoicingv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/invoicing/v1/invoicingv1connect"
	networkv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/network/v1/networkv1connect"
	opsv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/ops/v1/opsv1connect"
	projectv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/project/v1/projectv1connect"
	quotav1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/quota/v1/quotav1connect"
	storagev1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/storage/v1/storagev1connect"
	supportv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/support/v1/supportv1connect"
	walletv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/wallet/v1/walletv1connect"
	webhooksv1connect "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/webhooks/v1/webhooksv1connect"
)

func (c *commandContext) catalogClient() (catalogv1connect.CatalogServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return catalogv1connect.NewCatalogServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) healthClient() (healthv1connect.HealthServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return healthv1connect.NewHealthServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) projectClient() (projectv1connect.ProjectServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return projectv1connect.NewProjectServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) opsClient() (opsv1connect.OperationsServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return opsv1connect.NewOperationsServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) computeClient() (computev1connect.ComputeServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return computev1connect.NewComputeServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) sshKeyClient() (computev1connect.SSHKeysServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return computev1connect.NewSSHKeysServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) storageClient() (storagev1connect.StorageServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return storagev1connect.NewStorageServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) networkClient() (networkv1connect.NetworkServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return networkv1connect.NewNetworkServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) walletClient() (walletv1connect.WalletServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return walletv1connect.NewWalletServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) quotaClient() (quotav1connect.QuotaServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return quotav1connect.NewQuotaServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) auditClient() (auditv1connect.AuditServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return auditv1connect.NewAuditServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) bareMetalClient() (baremetalv1connect.BareMetalServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return baremetalv1connect.NewBareMetalServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) bareMetalCatalogClient() (baremetalv1connect.BareMetalCatalogServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return baremetalv1connect.NewBareMetalCatalogServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) bareMetalOrderClient() (baremetalv1connect.BareMetalOrderServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return baremetalv1connect.NewBareMetalOrderServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) bareMetalContractClient() (baremetalv1connect.BareMetalContractServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return baremetalv1connect.NewBareMetalContractServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) bareMetalHandoverClient() (baremetalv1connect.BareMetalHandoverServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return baremetalv1connect.NewBareMetalHandoverServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) invoicingClient() (invoicingv1connect.InvoicingServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return invoicingv1connect.NewInvoicingServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) webhooksClient() (webhooksv1connect.WebhooksServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return webhooksv1connect.NewWebhooksServiceClient(cfg.Client(), cfg.BaseURL()), nil
}

func (c *commandContext) supportClient() (supportv1connect.SupportServiceClient, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	return supportv1connect.NewSupportServiceClient(cfg.Client(), cfg.BaseURL()), nil
}
