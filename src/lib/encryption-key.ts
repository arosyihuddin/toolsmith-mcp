/**
 * The one key that encrypts every secret Toolsmith stores (sudo password,
 * upstream MCP secrets, browser credentials).
 *
 * Config: `security.encryption_key` (env TOOLSMITH_ENCRYPTION_KEY).
 * The old name `security.sudo_encryption_key` (env
 * TOOLSMITH_SUDO_ENCRYPTION_KEY) is still read, so existing installs keep
 * working without touching their config.
 */
export const ENCRYPTION_KEY_MIN_LENGTH = 32;

export function encryptionKeyValue(): string | undefined {
  return process.env.TOOLSMITH_ENCRYPTION_KEY || process.env.TOOLSMITH_SUDO_ENCRYPTION_KEY || undefined;
}

export function isEncryptionKeyConfigured(): boolean {
  const value = encryptionKeyValue();
  return !!value && value.length >= ENCRYPTION_KEY_MIN_LENGTH;
}

export function encryptionKeyMissingMessage(purpose: string): string {
  return `security.encryption_key (TOOLSMITH_ENCRYPTION_KEY) harus diatur, minimal ${ENCRYPTION_KEY_MIN_LENGTH} karakter, sebelum ${purpose}.`;
}

/** First 32 bytes of the configured key, or throws with a clear message. */
export function encryptionKeyBytes(purpose: string): Buffer {
  const value = encryptionKeyValue();
  if (!value || value.length < ENCRYPTION_KEY_MIN_LENGTH) throw new Error(encryptionKeyMissingMessage(purpose));
  return Buffer.from(value, "utf8").subarray(0, 32);
}
