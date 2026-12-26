import {
  CredentialError, createCredential, deleteCredential, listCredentials, updateCredential,
} from "../credentials/store";
import { isSecretEncryptionConfigured } from "../mcp/upstream/crypto";

const noStore = { "cache-control": "no-store" };

function failure(error: unknown) {
  if (error instanceof CredentialError) return Response.json({ error: error.message }, { status: error.status, headers: noStore });
  return Response.json({ error: "Gagal memproses akun." }, { status: 400, headers: noStore });
}

/**
 * Account vault for browser automation. Responses never include passwords:
 * the dashboard can set or replace one, never read it back.
 */
export async function handleCredentialsApi(request: Request, url: URL): Promise<Response | null> {
  if (url.pathname === "/api/credentials") {
    if (request.method === "GET") {
      return Response.json({ credentials: listCredentials(), encryptionConfigured: isSecretEncryptionConfigured() }, { headers: noStore });
    }
    if (request.method === "POST") {
      try {
        return Response.json({ credential: createCredential(await request.json()) }, { status: 201, headers: noStore });
      } catch (error) {
        return failure(error);
      }
    }
    return Response.json({ error: "Method not allowed" }, { status: 405 });
  }
  const match = url.pathname.match(/^\/api\/credentials\/([0-9a-f-]{36})$/);
  if (!match) return null;
  try {
    if (request.method === "PATCH") {
      return Response.json({ credential: updateCredential(match[1], await request.json()) }, { headers: noStore });
    }
    if (request.method === "DELETE") {
      if (!deleteCredential(match[1])) return Response.json({ error: "Akun tidak ditemukan." }, { status: 404 });
      return Response.json({ deleted: true }, { headers: noStore });
    }
    return Response.json({ error: "Method not allowed" }, { status: 405 });
  } catch (error) {
    return failure(error);
  }
}
