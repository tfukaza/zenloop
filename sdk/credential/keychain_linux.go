package credential

import "context"

func platformKeychain(ctx context.Context, op keychainOperation, serviceName, provider, key string) (string, KeychainState, error) {
	bus, err := openSecretBus(ctx)
	if err != nil {
		return "", secretErrorState(err), nil
	}
	defer bus.close()
	return secretKeychain(ctx, bus, op, serviceName, provider, key)
}
