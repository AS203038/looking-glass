/** Appends `node` to `target` (default `document.body`) so fixed overlays escape ancestor containing blocks. */
export function portal(node: HTMLElement, target: HTMLElement | null = null) {
	if (typeof document === 'undefined') return {};
	let host = target ?? document.body;
	host.appendChild(node);

	return {
		update(nextTarget: HTMLElement | null = null) {
			const nextHost = nextTarget ?? document.body;
			if (nextHost !== host) {
				host = nextHost;
				host.appendChild(node);
			}
		},
		destroy() {
			if (node.parentNode) {
				node.parentNode.removeChild(node);
			}
		}
	};
}
