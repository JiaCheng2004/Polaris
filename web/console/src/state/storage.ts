// Browsers can refuse access to their storage. The console works without it, and
// then forgets these settings on reload.

export function readSetting(name: string): string | null {
  try {
    return localStorage.getItem(name);
  } catch {
    return null;
  }
}

export function saveSetting(name: string, value: string): void {
  try {
    localStorage.setItem(name, value);
  } catch {
    // The setting lasts until the page is closed.
  }
}

/** Removes the credential that early versions of the console stored. */
export function removeStoredCredential(): void {
  try {
    sessionStorage.removeItem("polaris.token");
  } catch {
    // Without storage there is no stored credential either.
  }
}
