import { FlagType } from '~/types/Flag';
import { IRule } from '~/types/Rule';
import { IVariant } from '~/types/Variant';

import {
  addNamespaceToPath,
  canFetchUpdates,
  isMissingDefaultVariant,
  isSafeRedirectUrl,
  stringAsKey,
  titleCase,
  upperFirst
} from './helpers';

describe('addNamespaceToPath', () => {
  it('should return a path with the namespace key', () => {
    const path = '/';
    const key = 'example';
    const result = addNamespaceToPath(path, key);
    expect(result).toEqual('/namespaces/example/');
  });

  it('should leave a path with the same namespace key alone', () => {
    const path = '/namespaces/example';
    const key = 'example';
    const result = addNamespaceToPath(path, key);
    expect(result).toEqual('/namespaces/example');
  });

  it('handles existing noun in path', () => {
    const path = '/segments';
    const key = 'example';
    const result = addNamespaceToPath(path, key);
    expect(result).toEqual('/namespaces/example/segments');
  });

  it('handles existing noun in path with new key', () => {
    const path = '/namespaces/example/segments';
    const key = 'test';
    const result = addNamespaceToPath(path, key);
    expect(result).toEqual('/namespaces/test/segments');
  });
});

describe('upperFirst', () => {
  it('should convert first char to upper case', () => {
    const result = upperFirst('test is done');
    expect(result).toEqual('Test is done');
  });
});

describe('titleCase', () => {
  it('should convert first char to upper case for each word', () => {
    const result = titleCase('test is done');
    expect(result).toEqual('Test Is Done');
  });
});

describe('stringAsKey', () => {
  it('should convert a string to a key with spaces and lowercase', () => {
    const result = stringAsKey('test is done');
    expect(result).toEqual('test-is-done');
  });

  it('should convert a string to a key with spaces and uppercase', () => {
    const result = stringAsKey('Test Is Done');
    expect(result).toEqual('Test-Is-Done');
  });

  it('should remove unsupported characters from generated keys', () => {
    const result = stringAsKey('My / Test #1!');
    expect(result).toEqual('My-Test-1');
  });

  it('should preserve in-progress separator characters', () => {
    expect(stringAsKey('foo_')).toEqual('foo_');
    expect(stringAsKey('foo-bar')).toEqual('foo-bar');
    expect(stringAsKey('foo_-')).toEqual('foo_-');
  });
});

describe('isSafeRedirectUrl', () => {
  it('should return true for https URLs', () => {
    expect(isSafeRedirectUrl('https://example.com/logout')).toBe(true);
  });

  it('should return true for http URLs', () => {
    expect(isSafeRedirectUrl('http://example.com')).toBe(true);
  });

  it('should return false for javascript: URLs', () => {
    expect(isSafeRedirectUrl('javascript:alert(1)')).toBe(false);
  });

  it('should return false for data: URLs', () => {
    expect(isSafeRedirectUrl('data:text/html,<script>alert(1)</script>')).toBe(
      false
    );
  });

  it('should return false for file: URLs', () => {
    expect(isSafeRedirectUrl('file:///etc/passwd')).toBe(false);
  });

  it('should return false for protocol-relative URLs', () => {
    expect(isSafeRedirectUrl('//evil.com')).toBe(false);
  });

  it('should return false for empty string', () => {
    expect(isSafeRedirectUrl('')).toBe(false);
  });
});

describe('canFetchUpdates', () => {
  it('should return true when user is authenticated', () => {
    const session = { authenticated: true, required: true };
    expect(canFetchUpdates(session)).toBe(true);
  });

  it('should return false when user is not authenticated and auth is required', () => {
    const session = { authenticated: false, required: true };
    expect(canFetchUpdates(session)).toBe(false);
  });

  it('should return true when auth is not required', () => {
    const session = { authenticated: false, required: false };
    expect(canFetchUpdates(session)).toBe(true);
  });

  it('should return false when session is undefined', () => {
    expect(canFetchUpdates(undefined)).toBe(false);
  });

  it('should return false when session is null', () => {
    expect(canFetchUpdates(null)).toBe(false);
  });
});

describe('isMissingDefaultVariant', () => {
  const variants: IVariant[] = [{ key: 'value', name: '', description: '' }];
  const rules: IRule[] = [{ segments: ['segment'], distributions: [] }];

  it('should return true when variants exist without rules or a default variant', () => {
    expect(
      isMissingDefaultVariant({ type: FlagType.VARIANT, variants, rules: [] })
    ).toBe(true);
  });

  it('should return true when the default variant is null', () => {
    expect(
      isMissingDefaultVariant({
        type: FlagType.VARIANT,
        variants,
        defaultVariant: null
      })
    ).toBe(true);
  });

  it('should return false when a default variant is set', () => {
    expect(
      isMissingDefaultVariant({
        type: FlagType.VARIANT,
        variants,
        rules: [],
        defaultVariant: 'value'
      })
    ).toBe(false);
  });

  it('should return false when rules exist', () => {
    expect(
      isMissingDefaultVariant({ type: FlagType.VARIANT, variants, rules })
    ).toBe(false);
  });

  it('should return false when there are no variants', () => {
    expect(
      isMissingDefaultVariant({ type: FlagType.VARIANT, variants: [] })
    ).toBe(false);
  });

  it('should return false for boolean flags', () => {
    expect(isMissingDefaultVariant({ type: FlagType.BOOLEAN, variants })).toBe(
      false
    );
  });

  it('should return false when the flag type is not selected yet', () => {
    expect(isMissingDefaultVariant({ type: null, variants })).toBe(false);
  });
});
