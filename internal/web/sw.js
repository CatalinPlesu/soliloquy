// Service worker for Web Push. It is served at /sw.js so that its scope is
// the whole site. It does one thing, show pushes, and deliberately does not
// cache anything: offline caching was left out because it adds stale pages
// and cache invalidation for little gain on a live forum.

self.addEventListener("push", (event) => {
	const data = event.data.json();
	// The url is the tag, so pushes for different comments each get their own
	// notification and a repeat push for one comment replaces its
	// notification instead of stacking.
	event.waitUntil(
		self.registration.showNotification(data.title, {
			body: data.text,
			tag: data.url,
			data: { url: data.url },
		}),
	);
});

self.addEventListener("notificationclick", (event) => {
	const url = event.notification.data.url;
	event.notification.close();
	event.waitUntil(
		(async () => {
			// includeUncontrolled also finds tabs that were opened before the
			// service worker was registered.
			const windows = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
			const origin = self.location.origin;
			for (const window of windows) {
				if (!window.url.startsWith(origin + "/")) {
					continue;
				}
				// A tab that closed between matchAll and here, or a
				// browser that refuses a cross-client navigation, makes
				// navigate or focus throw. A window is then opened, as
				// when no tab was found.
				try {
					const client = await window.navigate(url);
					await client.focus();
					return;
				} catch (error) {
					break;
				}
			}
			await self.clients.openWindow(url);
		})(),
	);
});
