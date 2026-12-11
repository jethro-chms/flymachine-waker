import { runtime } from "./runtime";

export type AlertEvent = "wake_failed" | "not_woken" | "silent" | "unhealthy" | "recovered" | "expired";

export interface Alert {
  account: string;
  app: string;
  machine: string;
  event: AlertEvent;
  detail: string;
  at: string;
}

export const ALERT_TIMEOUT_MS = 10_000;

/** POSTs the alert to the webhook (10 s timeout); logs it, and any failure. */
export async function sendAlert(webhookUrl: string | null, alert: Alert): Promise<void> {
  const line = JSON.stringify(alert);
  if (webhookUrl === null) {
    console.log(`alert (no webhook set): ${line}`);
    return;
  }
  try {
    const response = await runtime.fetch(webhookUrl, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: line,
      signal: AbortSignal.timeout(ALERT_TIMEOUT_MS),
    });
    await response.body?.cancel();
    if (response.ok) console.log(`alert sent: ${line}`);
    else console.error(`alert webhook answered HTTP ${response.status}: ${line}`);
  } catch (err) {
    console.error(`alert webhook failed (${String(err)}): ${line}`);
  }
}
