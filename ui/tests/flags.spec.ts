import { expect, test } from '@playwright/test';

const exactText = (value: string) =>
  new RegExp(`^${value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}$`, 'i');

test.describe('Flags', () => {
  test.beforeEach(async ({ page }) => {
    await page.goto('/');
    await page.getByRole('link', { name: 'Flags' }).click();
  });

  test('can create flag', async ({ page }) => {
    await page.getByRole('button', { name: 'New Flag' }).click();
    await page.getByTestId('VARIANT_FLAG_TYPE').click();
    await page.getByLabel('Name').fill('Test Flag');
    await page.getByLabel('Description').click();
    await page.getByRole('button', { name: 'Create' }).click();
    await expect(page.getByText('Successfully created flag')).toBeVisible();
  });

  test('can update flag', async ({ page }) => {
    await page.getByRole('link', { name: 'test-flag' }).click();
    await page.getByLabel('Description').click();
    await page.getByLabel('Description').fill('Test flag description');
    await page.getByRole('button', { name: 'Update' }).click();
    await expect(page.getByText('Successfully updated flag')).toBeVisible();
  });

  test('can add variants to flag', async ({ page }) => {
    await page.getByRole('link', { name: 'test-flag' }).click();

    await test.step('add variant', async () => {
      await page.getByRole('button', { name: 'New Variant' }).click();
      await page
        .getByRole('dialog', { name: 'New Variant' })
        .locator('#key')
        .click();
      await page
        .getByRole('dialog', { name: 'New Variant' })
        .locator('#key')
        .fill('chrome');
      await page.getByRole('button', { name: 'Add' }).click();
      await page.getByRole('button', { name: 'Update' }).click();
      await expect(
        page.getByText('Successfully updated flag').last()
      ).toBeVisible();
    });

    await test.step('add another variant', async () => {
      await page.getByRole('button', { name: 'New Variant' }).click();
      await page
        .getByRole('dialog', { name: 'New Variant' })
        .locator('#key')
        .click();
      await page
        .getByRole('dialog', { name: 'New Variant' })
        .locator('#key')
        .fill('firefox');
      await page.getByRole('button', { name: 'Add' }).click();
      await page.getByRole('button', { name: 'Update' }).click();
      await expect(
        page.getByText('Successfully updated flag').last()
      ).toBeVisible();
    });

    await test.step('edit variant description', async () => {
      await page.getByText('chrome', { exact: true }).click();
      await page
        .getByRole('dialog', { name: 'Edit Variant' })
        .locator('#variant-description')
        .click();
      await page
        .getByRole('dialog', { name: 'Edit Variant' })
        .locator('#variant-description')
        .fill('chrome browser');
      await page
        .getByRole('dialog', { name: 'Edit Variant' })
        .getByRole('button', { name: 'Done' })
        .click();
      await page.getByRole('button', { name: 'Update' }).click();
      await expect(
        page.getByText('Successfully updated flag').last()
      ).toBeVisible();
    });

    await test.step('cancel variant description edit', async () => {
      const editVariant = page.getByRole('button', {
        name: 'Edit variant chrome',
        exact: true
      });
      await editVariant.click();
      const dialog = page.getByRole('dialog', { name: 'Edit Variant' });
      await dialog.getByLabel('Description').fill('discarded edit');
      await dialog.getByRole('button', { name: 'Cancel' }).click();
      await expect(dialog).toBeHidden();
      await expect(
        editVariant.getByText('chrome browser', { exact: true })
      ).toBeVisible();
    });

    await test.step('edit other variant description', async () => {
      await page.getByText('firefox', { exact: true }).click();
      await page
        .getByRole('dialog', { name: 'Edit Variant' })
        .locator('#variant-description')
        .click();
      await page
        .getByRole('dialog', { name: 'Edit Variant' })
        .locator('#variant-description')
        .fill('firefox browser');
      await page
        .getByRole('dialog', { name: 'Edit Variant' })
        .getByRole('button', { name: 'Done' })
        .click();
      await page.getByRole('button', { name: 'Update' }).click();
      await expect(
        page.getByText('Successfully updated flag').last()
      ).toBeVisible();
    });
  });

  test('can view flag in playground from header', async ({ page }) => {
    await page.getByRole('link', { name: 'test-flag' }).click();
    await page.getByRole('button', { name: 'View in Playground' }).click();
    await expect(
      page.getByRole('heading', { name: 'Playground' })
    ).toBeVisible();
    await expect(page.getByTestId('flagKey-select-button')).toHaveText(
      'Test Flag | Variant'
    );
  });

  test('can view flag in playground from Actions menu', async ({ page }) => {
    await page.getByRole('link', { name: 'test-flag' }).click();
    await page.getByRole('button', { name: 'Actions' }).click();
    await page.getByRole('menuitem', { name: 'View in Playground' }).click();
    await expect(
      page.getByRole('heading', { name: 'Playground' })
    ).toBeVisible();
    await expect(page.getByTestId('flagKey-select-button')).toHaveText(
      'Test Flag | Variant'
    );
  });

  test('can copy flag to new namespace', async ({ page }) => {
    test.setTimeout(30_000);

    await page.getByRole('link', { name: 'Settings' }).click();
    await page.getByRole('link', { name: 'Namespaces' }).click();
    await page.getByRole('button', { name: 'New Namespace' }).click();
    await page.getByLabel('Name', { exact: true }).fill('copy flag');
    await page.getByLabel('Description').fill('Copy Namespace');
    await page.getByRole('button', { name: 'Create' }).click();
    await expect(
      page.getByText('Successfully created namespace')
    ).toBeVisible();
    await page.getByRole('link', { name: 'Flags' }).click();
    await page.getByRole('link', { name: 'test-flag' }).click();

    // perform copy to new namespace
    await page.getByRole('button', { name: 'Actions' }).click();
    const copyAction = page.getByRole('menuitem', {
      name: 'Copy to Environment / Namespace'
    });
    await expect(copyAction).toBeEnabled({ timeout: 30000 });
    await copyAction.click();
    const namespaceSelect = page.getByRole('combobox', {
      name: 'Namespace'
    });
    await expect(namespaceSelect).toBeEnabled({ timeout: 30000 });
    await namespaceSelect.click();
    await page.getByRole('option', { name: 'copy flag', exact: true }).click();
    await page.getByRole('button', { name: 'Copy', exact: true }).click();
    await expect(page.getByText('Successfully copied flag')).toBeVisible();

    // switch to new namespace
    await page.getByRole('link', { name: 'Flags', exact: true }).click();
    await page
      .getByTestId('environment-namespace-switcher')
      .getByRole('button')
      .click();
    await page
      .getByTestId('namespace-listbox')
      .getByRole('button', { name: 'copy flag' })
      .click();

    // verify flag was copied
    await page.getByRole('link', { name: 'test-flag' }).click();

    // verify variants were copied
    await expect(page.getByText('chrome', { exact: true })).toBeVisible();
    await expect(page.getByText('firefox', { exact: true })).toBeVisible();
  });

  test('can copy flag to another environment', async ({ page }) => {
    test.setTimeout(30_000);

    await page.getByRole('link', { name: 'test-flag' }).click();

    await page.getByRole('button', { name: 'Actions' }).click();
    const copyAction = page.getByRole('menuitem', {
      name: 'Copy to Environment / Namespace'
    });
    await expect(copyAction).toBeEnabled({ timeout: 30000 });
    await copyAction.click();
    const environmentSelect = page.getByRole('combobox', {
      name: 'Environment'
    });
    await expect(environmentSelect).toBeEnabled({ timeout: 30000 });
    const currentEnvironmentName = (
      (await environmentSelect.textContent()) || ''
    )
      .trim()
      .toLowerCase();

    await environmentSelect.click();
    const environmentOptions = page.getByRole('option');
    await expect(environmentOptions.first()).toBeVisible({ timeout: 30000 });

    let targetEnvironmentName = '';
    const environmentOptionCount = await environmentOptions.count();
    for (let i = 0; i < environmentOptionCount; i++) {
      const option = environmentOptions.nth(i);
      const optionName = ((await option.textContent()) || '').trim();
      if (optionName && optionName.toLowerCase() !== currentEnvironmentName) {
        targetEnvironmentName = optionName;
        await option.click();
        break;
      }
    }

    test.skip(
      !targetEnvironmentName,
      'requires an alternate writable environment'
    );

    const namespaceSelect = page.getByRole('combobox', {
      name: 'Namespace'
    });
    await expect(namespaceSelect).toBeEnabled({ timeout: 30000 });
    await namespaceSelect.click();

    const namespaceOptions = page.getByRole('option');
    await expect(namespaceOptions.first()).toBeVisible({ timeout: 30000 });
    const targetNamespaceName = (
      (await namespaceOptions.first().textContent()) || ''
    ).trim();
    expect(targetNamespaceName).not.toBe('');
    await namespaceOptions.first().click();

    await page.getByRole('button', { name: 'Copy', exact: true }).click();
    await expect(page.getByText('Successfully copied flag')).toBeVisible();

    await page
      .getByTestId('environment-namespace-switcher')
      .getByRole('button')
      .click();
    await page
      .getByTestId('environment-listbox')
      .getByRole('button', { name: exactText(targetEnvironmentName) })
      .click();
    await page
      .getByTestId('namespace-listbox')
      .getByRole('button', { name: exactText(targetNamespaceName) })
      .click();

    await page.getByRole('link', { name: 'test-flag' }).click();
    await expect(page.getByText('chrome', { exact: true })).toBeVisible();
    await expect(page.getByText('firefox', { exact: true })).toBeVisible();
  });

  test('shows a notice until a default variant is set', async ({ page }) => {
    const notice = page.getByTestId('missing-default-variant');

    await test.step('create flag without variants', async () => {
      await page.getByRole('button', { name: 'New Flag' }).click();
      await page.getByTestId('VARIANT_FLAG_TYPE').click();
      await page.getByLabel('Name').fill('Missing Default');
      await page.getByRole('switch', { name: 'Enabled' }).click();
      await page.getByRole('button', { name: 'Create' }).click();
      await expect(page.getByText('Successfully created flag')).toBeVisible();
      await expect(
        page.getByRole('button', { name: 'New Variant' })
      ).toBeVisible();
      await expect(notice).toBeHidden();
    });

    await test.step('add variant without a default', async () => {
      await page.getByRole('button', { name: 'New Variant' }).click();
      await page
        .getByRole('dialog', { name: 'New Variant' })
        .locator('#key')
        .fill('value');
      await page.getByRole('button', { name: 'Add' }).click();
      await expect(notice).toBeVisible();

      // the notice does not block saving
      await page.getByRole('button', { name: 'Update' }).click();
      await expect(page.getByText('Successfully updated flag')).toBeVisible();
      await page.reload();
      await expect(notice).toBeVisible();
    });

    await test.step('set default variant from the notice', async () => {
      await notice
        .getByRole('button', { name: 'Set a default variant' })
        .click();
      await expect(
        page.getByRole('heading', { name: 'Default Rule' })
      ).toBeVisible();
      await expect(notice).toBeVisible();
      await expect(notice.getByRole('button')).toBeHidden();

      await page.locator('#defaultVariant-select-button').click();
      await page.getByRole('option', { name: 'value' }).click();
      await expect(notice).toBeHidden();
      await page.getByRole('button', { name: 'Update' }).click();
      await expect(page.getByText('Successfully updated flag')).toBeVisible();
    });

    await test.step('notice stays hidden after reload', async () => {
      await page.reload();
      await expect(page.getByText('value', { exact: true })).toBeVisible();
      await expect(notice).toBeHidden();
    });
  });

  test('can create flag with metadata', async ({ page }) => {
    await page.getByRole('button', { name: 'New Flag' }).click();
    await page.getByTestId('BOOLEAN_FLAG_TYPE').click();
    await page.getByLabel('Name').fill('Metadata Flag');
    await page.getByRole('button', { name: 'Add Metadata' }).click();
    await page.getByTestId('metadata-key-0').fill('foo');
    await page.getByTestId('metadata-value-0').fill('bar');
    await page.getByRole('button', { name: 'Add Metadata' }).click();
    await page.getByTestId('metadata-key-1').fill('baz');
    await page.getByTestId('metadata-type-1').click();
    await page.getByLabel('Object').getByText('Object').click();
    await page
      .getByTestId('metadata-value-1')
      .getByRole('textbox')
      .fill('{"foo":"bar","baz":{"boz":"1"}}');
    await page.getByRole('button', { name: 'Create' }).click();
    await expect(page.getByText('Successfully created flag')).toBeVisible();
    await expect(
      page.getByTestId('metadata-value-0').getByRole('textbox')
    ).toHaveText('{"baz":{"boz":"1"},"foo":"bar"}');
    await expect(page.getByTestId('metadata-value-1')).toBeDisabled();
  });

  test('can delete flag metadata', async ({ page }) => {
    await page.getByRole('link', { name: 'metadata-flag' }).click();
    await page.getByLabel('Remove metadata entry').first().click();
    await page.getByRole('button', { name: 'Update' }).click();
    await expect(
      page.getByText('Successfully updated flag').last()
    ).toBeVisible();
    await expect(page.getByTestId('metadata-value-0')).toBeDisabled();
  });

  test('can not update flag with duplicate metadata keys', async ({ page }) => {
    await page.getByRole('link', { name: 'metadata-flag' }).click();
    await page.getByRole('button', { name: 'Add Metadata' }).click();
    await page.getByTestId('metadata-key-1').fill('foo');
    await page.getByTestId('metadata-value-1').fill('bar');
    await expect(page.getByText('Key must be unique')).toBeVisible();
    await expect(page.getByRole('button', { name: 'Update' })).toBeDisabled();
  });

  test('can delete flag', async ({ page }) => {
    await page.getByRole('link', { name: 'test-flag' }).click();
    await page.getByRole('button', { name: 'Actions' }).click();
    await page.getByRole('menuitem', { name: 'Delete' }).click();
    await page.getByRole('button', { name: 'Delete' }).click();
    await expect(page.getByText('Successfully deleted flag')).toBeVisible();
  });
});
