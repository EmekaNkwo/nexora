import { expect, test } from "playwright/test";

const DEVICE_ID = /^[A-Z]{3}-\d{4}$/;

test("devices stream from the Go backend and history renders from REST", async ({ page }) => {
  await page.goto("/devices");

  const deviceLinks = page.getByRole("link", { name: DEVICE_ID });
  await expect(deviceLinks.first()).toBeVisible();

  // The live table can re-render between locating and clicking, so assert on the id
  // that ends up in the URL rather than one read beforehand.
  await deviceLinks.first().click();
  await expect(page).toHaveURL(/\/devices\/[A-Z]{3}-\d{4}$/);

  const chart = page.getByTestId("history-chart");
  await expect(chart).toBeVisible();
  await expect(chart.locator(".recharts-surface").first()).toBeVisible();

  // Backend mode reports the history resolution; the simulator's regenerated
  // marker must never appear.
  await expect(page.getByText("raw samples")).toBeVisible();
  await expect(page.getByText(/regenerated/i)).toHaveCount(0);
});
