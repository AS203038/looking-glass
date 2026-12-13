const FOCUSABLE_SELECTOR = [
	'a[href]',
	'button:not([disabled])',
	'input:not([disabled])',
	'select:not([disabled])',
	'textarea:not([disabled])',
	'[tabindex]:not([tabindex="-1"])'
].join(', ');

let lockCount = 0;
let previousOverflow = '';

function lockBodyScroll() {
	if (typeof document === 'undefined') return;
	if (lockCount === 0) {
		previousOverflow = document.body.style.overflow;
		document.body.style.overflow = 'hidden';
	}
	lockCount++;
}

function unlockBodyScroll() {
	if (typeof document === 'undefined' || lockCount === 0) return;
	lockCount--;
	if (lockCount === 0) {
		document.body.style.overflow = previousOverflow;
		previousOverflow = '';
	}
}

function getFocusableElements(container: HTMLElement): HTMLElement[] {
	return Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
		(el) => el.getAttribute('aria-hidden') !== 'true'
	);
}

/** Traps keyboard Tab focus inside `node` and locks body scroll while `active`. */
export function focusTrap(node: HTMLElement, active = true) {
	let isActive = false;

	function onKeyDown(e: KeyboardEvent) {
		if (!isActive || e.key !== 'Tab') return;
		const items = getFocusableElements(node);
		if (items.length === 0) {
			e.preventDefault();
			return;
		}
		const first = items[0];
		const last = items[items.length - 1];
		const current = document.activeElement as HTMLElement | null;

		if (e.shiftKey) {
			if (!current || current === first || !node.contains(current)) {
				e.preventDefault();
				last.focus();
			}
		} else if (!current || current === last || !node.contains(current)) {
			e.preventDefault();
			first.focus();
		}
	}

	function enable() {
		if (isActive) return;
		isActive = true;
		lockBodyScroll();
		node.addEventListener('keydown', onKeyDown);
	}

	function disable() {
		if (!isActive) return;
		isActive = false;
		node.removeEventListener('keydown', onKeyDown);
		unlockBodyScroll();
	}

	if (active) enable();

	return {
		update(nextActive: boolean) {
			if (nextActive) enable();
			else disable();
		},
		destroy() {
			disable();
		}
	};
}
