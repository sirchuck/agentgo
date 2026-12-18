/* AgentGO Phase 5: notification-only service worker. No fetch interception,
 * application caching, or background execution of AgentGO tasks. */
self.addEventListener('push', (event) => {
  let data = {};
  try { if (event.data) data = event.data.json() || {}; } catch (_) { data = {}; }
  const title = String(data.title || 'AgentGO');
  const body = String(data.body || 'AgentGO has an Agentic update.');
  event.waitUntil(self.registration.showNotification(title, {
    body, tag: 'agentgo-agentic-' + String(data.event || 'progress'),
    icon: '/assets/agentgo-icon-192.png',
    badge: '/assets/agentgo-icon-192.png',
    data: { url: '/?agentgo_reconnect=1' }
  }));
});
self.addEventListener('notificationclick', (event) => {
  event.notification.close();
  event.waitUntil((async () => {
    const target = new URL('/?agentgo_reconnect=1', self.registration.scope);
    const windows = await clients.matchAll({ type: 'window', includeUncontrolled: true });
    for (const client of windows) {
      if (new URL(client.url).origin === target.origin) {
        await client.navigate(target.href);
        await client.focus();
        return;
      }
    }
    await clients.openWindow(target.href);
  })());
});
