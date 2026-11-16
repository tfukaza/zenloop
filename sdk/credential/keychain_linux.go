package credential

import "context"

func platformKeychain(ctx context.Context, op keychainOperation, provider, key string) (string, KeychainState, error) {
	bus, err := openSecretBus(ctx)
	if err != nil {
		return "", secretErrorState(err), nil
	}
	defer bus.close()
	return secretKeychain(ctx, bus, op, provider, key)
}
