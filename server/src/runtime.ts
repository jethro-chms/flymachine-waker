/**
 * The waker's clock and outbound fetch. Everything that reads the time or
 * makes an outbound request goes through here, so tests can replace either.
 */
export const runtime = {
  now(): number {
    return Date.now();
  },
  fetch(url: string, init: RequestInit): Promise<Response> {
    return fetch(url, init);
  },
};

export function iso(ms: number): string {
  return new Date(ms).toISOString();
}
