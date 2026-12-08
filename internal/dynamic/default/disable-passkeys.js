(() => {
  const guard = Symbol.for('odda.disablePasskeys');
  if (globalThis[guard]) return;
  globalThis[guard] = true;

  const abortError = (signal) =>
    signal && signal.reason !== undefined
      ? signal.reason
      : new DOMException('The user aborted a request.', 'AbortError');

  const cancelError = () =>
    new DOMException('The operation either timed out or was not allowed.', 'NotAllowedError');

  if (typeof PublicKeyCredential === 'function') {
    PublicKeyCredential.isUserVerifyingPlatformAuthenticatorAvailable = () => Promise.resolve(false);
    if (typeof PublicKeyCredential.isConditionalMediationAvailable === 'function') {
      PublicKeyCredential.isConditionalMediationAvailable = () => Promise.resolve(false);
    }
    if (typeof PublicKeyCredential.getClientCapabilities === 'function') {
      const origCapabilities = PublicKeyCredential.getClientCapabilities;
      const disabledCapabilities = [
        'conditionalCreate',
        'conditionalGet',
        'hybridTransport',
        'passkeyPlatformAuthenticator',
        'userVerifyingPlatformAuthenticator',
      ];
      PublicKeyCredential.getClientCapabilities = function () {
        return Promise.resolve(origCapabilities.apply(this, arguments)).then((caps) => {
          const copy = Object.assign({}, caps);
          for (const key of disabledCapabilities) {
            if (key in copy) copy[key] = false;
          }
          return copy;
        });
      };
    }
  }

  if (typeof CredentialsContainer === 'function' && CredentialsContainer.prototype) {
    for (const method of ['create', 'get']) {
      const orig = CredentialsContainer.prototype[method];
      if (typeof orig !== 'function') continue;
      CredentialsContainer.prototype[method] = function (options) {
        if (options && typeof options === 'object' && options.publicKey) {
          if (options.signal && options.signal.aborted) {
            return Promise.reject(abortError(options.signal));
          }
          if (method === 'get' && options.mediation === 'conditional') {
            return new Promise((_, reject) => {
              if (options.signal && typeof options.signal.addEventListener === 'function') {
                options.signal.addEventListener('abort', () => reject(abortError(options.signal)), { once: true });
              }
            });
          }
          return Promise.reject(cancelError());
        }
        return orig.apply(this, arguments);
      };
    }
  }
})();
