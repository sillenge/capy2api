import { el, check, tick } from './helpers.js';

export async function testUsage() {
  document.querySelector('[data-tab="accounts"]').click();
  const usage = el('accounts-body').querySelector('.account-usage');
  check(usage.textContent.includes('输入 999.0M · 输出 1.0M · 缓存 2.5k · 总量 1.0B') && el('accounts-usage').textContent.includes('失败 1 次'), '账号用量和列表总量不重复计入缓存');
  usage.querySelector('button').click();
  await tick();
  check(el('account-failure-dialog').open && el('account-failure-list').textContent.includes('429 · 请求受限'), '点击邮箱下的失败次数查看详情');
  el('account-failure-dialog').querySelector('.close-button').click();
  const fetch = window.fetch;
  const calls = [];
  const requests = Array.from({ length: 123 }, (_, index) => ({
    at: '2026-12-21T10:01:00Z', keyName: `测试 ${index + 1}`, keyId: 'key-1', accountName: '账号 1', accountId: 'acct-1',
    model: 'deepseek/deepseek-v4.1-flash-ads', status: 200, routes: [{ name: '直连', attempts: 1, failures: 0 }],
    firstTokenMs: 45, durationMs: 2500, inputTokens: 100000, outputTokens: 250, cachedInputTokens: 10000,
  }));
  Object.assign(requests[1], { firstTokenMs: null, inputTokens: 99999, outputTokens: 100000, cachedInputTokens: 9999 });
  Object.assign(requests[2], { durationMs: 0, inputTokens: 0, cachedInputTokens: null });
  Object.assign(requests[3], { cachedInputTokens: 0 });
  window.fetch = async (url, options) => {
    if (!url.startsWith('/admin/api/usage?')) return fetch(url, options);
    const query = new URL(url, location.origin).searchParams;
    const limit = Number(query.get('limit'));
    const offset = Number(query.get('offset'));
    calls.push([limit, offset]);
    return Response.json({ total: requests.length, requests: requests.slice(offset, offset + limit),
      summary: { requests: 123, averageDurationMs: 2500, averageTokenRate: 100, tokenRateSamples: 120 } });
  };
  try {
    document.querySelector('[data-tab="usage"]').click();
    await tick();
    const rows = el('usage-requests-body').rows;
    const value = (index, name) => rows[index].querySelector('.usage-' + name).textContent;
    check(rows.length === 20 && rows[0].cells.length === 7 && el('usage-prev').disabled, '默认显示 20 条请求和 7 列');
    check(value(0, 'first') === '0.045 s' && value(0, 'duration') === '2.5 s' && value(0, 'tps') === '100.0 tok/s', '延迟单位和总耗时 TPS');
    check(value(0, 'input') === '100.0k' && value(0, 'cache') === '10.0k' && value(0, 'hit') === '10.0%', '用量阈值与缓存命中率');
    check(value(1, 'first') === '—' && value(1, 'output') === '100.0k' && !value(1, 'input').includes('k') && !value(1, 'cache').includes('k'), '输入输出和缓存缩写阈值');
    check(value(2, 'tps') === '—' && value(2, 'cache') === '—' && value(2, 'hit') === '—' && value(3, 'hit') === '0.0%', '零耗时、未提供与零命中');
    check(rows[0].querySelectorAll('.usage-tokens svg').length === 4 && !/[\u4e00-\u9fff]/.test(rows[0].cells[6].textContent), '用量采用四个图标，无中文标签');
    check(el('usage-duration').textContent === '2.5 s' && el('usage-token-rate').textContent === '100.0 tok/s', '摘要与明细单位一致');
    for (const size of [50, 100]) {
      el('usage-page-size').value = String(size);
      el('usage-page-size').dispatchEvent(new Event('change'));
      await tick();
      check(rows.length === size && el('usage-prev').disabled, '切换每页条数后回到首页');
      el('usage-next').click();
      await tick();
      check(calls.at(-1)[1] === size && rows[0].cells[1].textContent.startsWith(`测试 ${size + 1}`), '翻页读取对应数据');
    }
    check(rows.length === 23 && el('usage-next').disabled && el('usage-page').textContent === '2 / 2', '超过 100 条的尾页');
    const previous = calls.length;
    el('usage-refresh').click();
    await tick();
    check(calls.length === previous + 1 && calls.at(-1).join() === '100,100', '手动刷新保留页码和条数');
    el('usage-prev').click();
    await tick();
    check(rows.length === 100 && el('usage-prev').disabled, '回到上一页');
  } finally {
    window.fetch = fetch;
    document.querySelector('[data-tab="accounts"]').click();
  }
}
