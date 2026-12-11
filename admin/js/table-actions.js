import { action } from './ui.js';
import { api } from './api.js';
import { refresh } from './overview.js';

export function toggleAction(cell, kind, record) {
  action(cell, record.enabled ? '停用' : '启用', async () => {
    await api(`/${kind}/${record.id}/toggle`, { enabled: !record.enabled });
    await refresh();
  }, record.enabled);
}
