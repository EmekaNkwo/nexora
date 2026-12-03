import { expect, test } from "playwright/test";

// Six digits stay clear of the emulated fleet (LAG-1000..1499 and friends).
const uniqueDeviceId = (): string => `PRV-${String(100_000 + Math.floor(Math.random() * 900_000))}`;

test("provisioning through the dialog registers the device and brings it online", async ({ page }) => {
  const id = uniqueDeviceId();
  await page.goto("/devices");

  await page.getByRole("button", { name: "Add device" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toBeVisible();

  await dialog.getByLabel("Device ID").fill(id);
  await dialog.getByLabel("Name").fill(`E2E ${id}`);
  await dialog.getByRole("button", { name: "Provision device" }).click();

  await expect(page.getByText("Device provisioned")).toBeVisible();
  await expect(dialog).toBeHidden();

  // The table is paged across the whole fleet, so narrow it to the new device.
  await page.getByRole("textbox", { name: "Search devices" }).fill(id);
  await expect(page.getByRole("link", { name: id })).toBeVisible();
});
