import { expect, test } from "playwright/test";

const DEVICE_ID = /^[A-Z]{3}-\d{4}$/;

test("devices stream from the Go backend and history renders from REST", async ({ page }) => {
  await page.goto("/devices");

  const deviceLinks = page.getByRole("link", { name: DEVICE_ID });
  await expect(deviceLinks.first()).toBeVisible({ timeout: 30_000 });

  const id = (await deviceLinks.first().textContent())?.trim() ?? "";
  expect(id).toMatch(DEVICE_ID);

  await deviceLinks.first().click();
  await expect(page).toHaveURL(new RegExp(`/devices/${id}$`));

  const chart = page.getByTestId("history-chart");
  await expect(chart).toBeVisible();
  await expect(chart.locator(".recharts-surface").first()).toBeVisible({ timeout: 30_000 });

  // Backend mode reports the history resolution; the simulator's regenerated
  // marker must never appear.
  await expect(page.getByText("raw samples")).toBeVisible({ timeout: 30_000 });
  await expect(page.getByText(/regenerated/i)).toHaveCount(0);
});
