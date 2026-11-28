//go:build darwin && cgo

package credential

/*
#cgo CFLAGS: -Wno-deprecated-declarations
#cgo LDFLAGS: -framework CoreFoundation -framework Security
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>
#include <stdlib.h>
#include <string.h>

#define ZEN_KEYCHAIN_LOCKED -400001

static OSStatus zen_keychain(int op, const char *service, const char *account,
 const unsigned char *key, long keylen, unsigned char **output, long *outputlen,
 int allow_ui) {
 SecKeychainRef login = NULL;
 OSStatus status = SecKeychainCopyDefault(&login);
 if (status != errSecSuccess) return status;
 SecKeychainStatus flags = 0;
 status = SecKeychainGetStatus(login, &flags);
 if (status != errSecSuccess) { CFRelease(login); return status; }
 if (!(flags & kSecUnlockStateStatus)) { CFRelease(login); return ZEN_KEYCHAIN_LOCKED; }
 CFStringRef svc = CFStringCreateWithCString(NULL, service, kCFStringEncodingUTF8);
 CFStringRef acc = CFStringCreateWithCString(NULL, account, kCFStringEncodingUTF8);
 CFArrayRef search = CFArrayCreate(NULL, (const void **)&login, 1, &kCFTypeArrayCallBacks);
 CFMutableDictionaryRef query = CFDictionaryCreateMutable(NULL, 0,
  &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
 CFDictionarySetValue(query, kSecClass, kSecClassGenericPassword);
 CFDictionarySetValue(query, kSecAttrService, svc);
 CFDictionarySetValue(query, kSecAttrAccount, acc);
 CFDictionarySetValue(query, kSecMatchSearchList, search);
 CFDictionarySetValue(query, kSecUseAuthenticationUI,
  allow_ui ? kSecUseAuthenticationUIAllow : kSecUseAuthenticationUIFail);
 if (op == 0 || op == 3) {
  CFTypeRef result = NULL;
  CFDictionarySetValue(query, kSecMatchLimit, kSecMatchLimitOne);
  CFDictionarySetValue(query, op == 0 ? kSecReturnData : kSecReturnAttributes, kCFBooleanTrue);
  status = SecItemCopyMatching(query, &result);
  if (status == errSecSuccess && op == 0) {
   if (!result || CFGetTypeID(result) != CFDataGetTypeID() || CFDataGetLength(result) > 65536) {
    status = errSecDecode;
   } else {
    *outputlen = CFDataGetLength(result);
    *output = malloc(*outputlen ? *outputlen : 1);
    if (!*output) status = errSecAllocate;
    else memcpy(*output, CFDataGetBytePtr(result), *outputlen);
   }
  }
  if (result) CFRelease(result);
 } else if (op == 2) {
  status = SecItemDelete(query);
 } else {
  CFDataRef value = CFDataCreate(NULL, key, keylen);
  const void *keys[] = { kSecValueData };
  const void *values[] = { value };
  CFDictionaryRef changes = CFDictionaryCreate(NULL, keys, values, 1,
   &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
  status = SecItemUpdate(query, changes);
  if (status == errSecItemNotFound) {
   CFDictionaryRemoveValue(query, kSecMatchSearchList);
   CFDictionarySetValue(query, kSecUseKeychain, login);
   CFDictionarySetValue(query, kSecValueData, value);
   status = SecItemAdd(query, NULL);
  }
  CFRelease(changes);
  CFRelease(value);
 }
 CFRelease(query); CFRelease(search); CFRelease(acc); CFRelease(svc); CFRelease(login);
 return status;
}
*/
import "C"

import (
	"context"
	"errors"
	"unsafe"
)

func macNativeKeychain(ctx context.Context, op keychainOperation, serviceName, provider, key string) (string, KeychainState, error) {
	var allowUI C.int
	if op == keychainAuthorize {
		op = keychainRead
		allowUI = 1
	}
	service, account := C.CString(serviceName), C.CString(provider)
	defer C.free(unsafe.Pointer(service))
	defer C.free(unsafe.Pointer(account))
	var input *C.uchar
	if key != "" {
		input = (*C.uchar)(unsafe.Pointer(unsafe.StringData(key)))
	}
	var output *C.uchar
	var length C.long
	status := C.zen_keychain(C.int(op), service, account, input, C.long(len(key)), &output, &length, allowUI)
	if output != nil {
		defer C.free(unsafe.Pointer(output))
	}
	switch status {
	case C.errSecSuccess:
		if op == keychainRead {
			return string(C.GoBytes(unsafe.Pointer(output), C.int(length))), KeychainPresent, nil
		}
		if op == keychainDelete {
			return "", KeychainMissing, nil
		}
		return "", KeychainPresent, nil
	case C.errSecItemNotFound:
		return "", KeychainMissing, nil
	case C.ZEN_KEYCHAIN_LOCKED:
		return "", KeychainLocked, nil
	case C.errSecAuthFailed, C.errSecInteractionNotAllowed, C.errSecNoAccessForItem, C.errSecUserCanceled:
		return "", KeychainDenied, nil
	default:
		return "", KeychainUnavailable, nil
	}
}

// Legacy macOS keychain UI policy is process-wide. Serialize this adapter's calls,
// restore the previous policy on every path, and leave store lock state unchanged.
// Embedders that also call Security.framework must coordinate those operations.
var macKeychainGate = make(chan struct{}, 1)
var macInteractionAllowed = func() (bool, error) {
	var allowed C.Boolean
	if C.SecKeychainGetUserInteractionAllowed(&allowed) != C.errSecSuccess {
		return false, errors.New("cannot inspect keychain interaction policy")
	}
	return allowed != 0, nil
}
var macSetInteractionAllowed = func(allowed bool) error {
	var value C.Boolean
	if allowed {
		value = 1
	}
	if C.SecKeychainSetUserInteractionAllowed(value) != C.errSecSuccess {
		return errors.New("cannot set keychain interaction policy")
	}
	return nil
}
var macKeychainOperation = macNativeKeychain

func platformKeychain(ctx context.Context, op keychainOperation, serviceName, provider, key string) (value string, state KeychainState, err error) {
	select {
	case macKeychainGate <- struct{}{}:
	case <-ctx.Done():
		return "", KeychainUnavailable, ctx.Err()
	}
	defer func() { <-macKeychainGate }()
	if err := ctx.Err(); err != nil {
		return "", KeychainUnavailable, err
	}
	allowed, err := macInteractionAllowed()
	if err != nil {
		return "", KeychainUnavailable, err
	}
	defer func() {
		if restoreErr := macSetInteractionAllowed(allowed); restoreErr != nil {
			value, state, err = "", KeychainUnavailable, restoreErr
		}
	}()
	if err := macSetInteractionAllowed(op == keychainAuthorize); err != nil {
		return "", KeychainUnavailable, err
	}
	if err := ctx.Err(); err != nil {
		return "", KeychainUnavailable, err
	}
	return macKeychainOperation(ctx, op, serviceName, provider, key)
}
