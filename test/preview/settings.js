import { el, check, tick } from './helpers.js';

export async function testSettings(writes) {
  const tab = name => document.querySelector(`[data-tab="${name}"]`);
  const save = async () => {
    el('settings-submit').click();
    await tick();
  };
  check(tab('registration').hidden && !tab('mailbox-test') && !el('mail-views').hidden && el('mailbox-test-button').hidden && !tab('mail-index').hidden, '普通模式隐藏测试入口，保留邮箱管理');
  tab('registration').click();
  check(el('registration-panel').hidden, '关闭时不能直接切换至测试页');
  tab('settings').click();
  check(!el('settings-panel').hidden && el('settings-form').closest('main') && !document.querySelector('dialog[open]'), '设置为独立页面');
  el('developer-mode').click();
  el('settings-reset').click();
  check(!el('developer-mode').checked && el('heartbeat-interval').value === '1800', '撤销未保存的设置');
  el('developer-mode').click();
  el('min-warm').value = '12';
  el('max-warm').value = '9';
  await save();
  check(el('settings-error').textContent.includes('下限'), '热池上下限检查');
  el('max-warm').value = '22';
  el('min-cold').value = '3';
  el('max-cold').value = '3';
  await save();
  check(el('settings-error').textContent.includes('冷池'), '检查冷池补充下限');
  el('max-cold').value = '15';
  el('cold-idle').value = '45';
  el('heartbeat-interval').value = '90';
  await save();
  check(writes.at(-1).body.minColdAccounts === 3 && writes.at(-1).body.maxColdAccounts === 15 && writes.at(-1).body.coldIdleMinutes === 45, '保存冷池设置');
  check(writes.at(-1).body.minWarmAccounts === 12 && writes.at(-1).body.maxWarmAccounts === 22, '保存热池上下限');
  check(writes.at(-1).body.developerMode && writes.at(-1).body.heartbeatIntervalSeconds === 90, '同时保存心跳和开发者模式');
  check(!tab('registration').hidden && !el('mailbox-test-button').hidden, '开启后显示注册测试和邮箱内的接码测试');
  tab('accounts').click();
  tab('settings').click();
  check(el('developer-mode').checked && el('heartbeat-interval').value === '90', '切换页面保留已保存设置');
  el('developer-mode').click();
  await save();
  tab('accounts').click();
  el('add-button').click();
  check(el('test-account-mailbox').hidden && el('browser-test-button').hidden, '关闭后隐藏账号测试快捷方式');
  el('account-dialog').close();
  await tick();
  tab('settings').click();
  el('developer-mode').click();
  await save();
  tab('accounts').click();
}
