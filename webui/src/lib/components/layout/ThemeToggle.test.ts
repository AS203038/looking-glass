import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render } from '@testing-library/svelte';
import { get } from 'svelte/store';
import { preference } from '$lib/theme';
import ThemeToggle from './ThemeToggle.svelte';

vi.mock('$app/env', () => ({ browser: true }));

describe('ThemeToggle', () => {
	beforeEach(() => {
		localStorage.clear();
		document.documentElement.classList.remove('dark', 'theme-transitioning');
		preference.set('system');
	});

	afterEach(() => {
		preference.set('system');
		document.documentElement.classList.remove('dark', 'theme-transitioning');
		localStorage.clear();
	});

	it('renders without entrance animation on mount and animates icon while cycling preference on click', async () => {
		const { getByRole } = render(ThemeToggle);

		const button = getByRole('button', { name: 'Theme: System (switch to light)' });
		expect(button.querySelector('span')?.classList.contains('lg-theme-icon-enter')).toBe(false);

		await fireEvent.click(button);
		expect(get(preference)).toBe('light');
		expect(button.getAttribute('aria-label')).toBe('Theme: Light (switch to dark)');
		expect(button.querySelector('span')?.classList.contains('lg-theme-icon-enter')).toBe(true);

		await fireEvent.click(button);
		expect(get(preference)).toBe('dark');
		expect(button.getAttribute('aria-label')).toBe('Theme: Dark (switch to system)');
		expect(button.querySelector('span')?.classList.contains('lg-theme-icon-enter')).toBe(true);
	});
});
