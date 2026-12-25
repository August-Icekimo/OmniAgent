"""確認往返的安全回歸測試：誰的「好」算數、一次「好」放行什麼。不連資料庫、不執行真工具。

需要 brain 的相依套件，在 brain image 裡跑（於 repo 根目錄；image 名稱見 podman ps）：
    podman run --rm --network none -v "$PWD:/repo:ro" -w /repo --entrypoint python <brain image> -B test_confirm_safety.py
"""
import asyncio
import json
import os
import sys
from types import SimpleNamespace as NS

sys.path.insert(0, os.path.abspath('omni-agent/brain') if os.path.isdir('omni-agent/brain') else '/app')

import main
from agent import graph
from agent.confirm import ADMIN_ONLY_CONFIRM_REPLY, is_affirmative, is_cancel, is_confirm_question
from llm import Message, Role, ToolCall

WOL = ('wake_on_lan', {'mac': 'AA'})
RESTART = ('cockpit', {'action': 'restart_service', 'service': 'B'})
VIDEO = ('analyze_video_url', {'url': 'https://youtu.be/x'})


def test_wording():
    for t in ('@Cindy 好', '@Cindy好', 'Cindy 好', '@Cindy_bot 好', '@CindyBot 好', '@OmniAgent_Cindy 好'):
        assert is_affirmative(t), t
    for t in ('@CindyLee 好', '@Cindy_Lee 好', '@CindyBotany 好', '@alice_cindy 好', '好❓', '好❔', '好⁉️'):
        assert not is_affirmative(t), t
    assert not is_cancel('@CindyLee 取消')
    assert is_confirm_question('好❓') and is_confirm_question('@Cindy 取消？')


def run_tools(calls, role, confirmed=False, initiator=None, needs=()):
    """跑一次 tools_node，回傳 (輸出, 實際執行的工具名稱)。needs：執行中才說要確認的工具。"""
    ran = []

    async def fake(name, args, router, confirmed=False):
        ran.append(name)
        return {'needs_confirmation': True} if name in needs and not confirmed else {'success': True, 'data': {}}

    msgs = [Message(role=Role.USER, content='x'),
            Message(role=Role.ASSISTANT, content='', tool_calls=[
                ToolCall(id=f't{i}', name=n, arguments=a) for i, (n, a) in enumerate(calls)])]
    real, graph.execute_tool = graph.execute_tool, fake
    try:
        out = asyncio.run(graph.tools_node({
            'messages': msgs, 'user_role': role, 'model_router': None,
            'confirmation_received': confirmed, 'resume_initiator_role': initiator}))
    finally:
        graph.execute_tool = real
    return out, ran


def test_batch():
    out, ran = run_tools([WOL], 'admin')
    assert ran == [] and '「喚醒 AA」' in out['final_reply']
    # 每個會放行的動作都要列出來；前面的唯讀工具也不能先跑（恢復時會重跑）
    out, ran = run_tools([VIDEO, WOL, RESTART], 'admin')
    assert ran == [] and '喚醒 AA' in out['final_reply'] and 'restart_service B' in out['final_reply'], out['final_reply']
    assert out['pending_tools']['initiator_role'] == 'admin'
    out, ran = run_tools([WOL, RESTART], 'admin', confirmed=True, initiator='admin')
    assert ran == ['wake_on_lan', 'cockpit'] and out['confirmation_received'] is False
    # 成員發起：沒權限的工具不列、不跑；之後由 admin 確認也不會變成有權限
    out, ran = run_tools([RESTART, VIDEO], 'member', needs=('analyze_video_url',))
    assert ran == ['analyze_video_url'] and out['pending_tools']['initiator_role'] == 'member'
    out, ran = run_tools([RESTART, VIDEO], 'admin', confirmed=True, initiator='member')
    assert ran == ['analyze_video_url'], ran
    # 舊格式的 pending 沒有 initiator_role：照原本行為
    assert run_tools([WOL], 'admin', confirmed=True)[1] == ['wake_on_lan']


class FakePool:
    """只支援 _take_pending_confirm 用到的操作。"""
    def __init__(self, pending): self.pending = pending
    def acquire(self): return self
    def transaction(self): return self
    async def __aenter__(self): return self
    async def __aexit__(self, *a): return False
    async def fetchrow(self, *a): return self.pending and {'value': json.dumps(self.pending), 'fresh': True}
    async def execute(self, *a): self.pending = None


def run_turn(messages, initiator='admin', kind='group'):
    """跑一個 turn，回傳 (恢復執行的呼叫參數或 None, pending 是否還在, 直接回覆的文字)。"""
    pool = FakePool({'messages': ['stored'], 'initiator_role': initiator})
    seen, replies, statuses = [], [], []

    async def conv(**kw):
        seen.append(kw)
        return {'cancelled': False, 'multimodal_failed': False, 'reply_text': 'r', 'model_used': 'm',
                'context_tokens': 0, 'context_length': 1}

    async def finish(pool, turn_id, text, status='done', **kw):
        replies.append(text)
        statuses.append(status)

    saved = main._execute_conversation, main._finish_turn
    main._execute_conversation, main._finish_turn = conv, finish
    main.app.state.db_pool, main.app.state.stt_model = pool, None
    try:
        asyncio.run(main._process_turn_core(NS(
            turn_id='t', chat_kind=kind, chat_id='c', chat_title='', platform='telegram', user_id='u-admin',
            messages=messages)))
    finally:
        main._execute_conversation, main._finish_turn = saved
    # 處理中出錯也會「沒恢復」，不能當成通過
    assert statuses == ['done'] and replies[0] != main.TURN_FAILED_REPLY, (statuses, replies)
    resumed = next((k for k in seen if k['confirmation_received']), None)
    return resumed, pool.pending is not None, replies[0]


def msg(who, text, photo=False):
    att = main.AttachmentModel.model_construct(media_type='image', file_id='f', local_path='/x', file_name='x.jpg') if photo else None
    return NS(user_id='' if who == 'guest' else f'u-{who}', sender_name=who, sender_role=who, text=text,
              message_type='image' if photo else 'text', attachment=att, source_message_id='1', confirm_only=False)


def test_turn():
    # 成員的「好」＋admin 沒文字的圖：不能借 admin 的身分，pending 要留著
    for word in ('@Cindy 好', '@Cindy 取消'):
        resumed, kept, _ = run_turn([msg('member', word), msg('admin', '', photo=True)])
        assert resumed is None and kept, word
    resumed, kept, reply = run_turn([msg('member', '@Cindy 好')])
    assert resumed is None and kept and reply == ADMIN_ONLY_CONFIRM_REPLY
    resumed, kept, _ = run_turn([msg('admin', '@Cindy 好'), msg('guest', '@Cindy 哈囉')])
    assert resumed is None and kept
    # 正常路徑不能壞
    resumed, kept, _ = run_turn([msg('member', '@Cindy 哈囉'), msg('admin', '@Cindy 好')])
    assert resumed['speaker_role'] == 'admin' and resumed['resume_initiator_role'] == 'admin' and not kept
    assert run_turn([msg('admin', '好'), msg('admin', '', photo=True)])[0]
    assert run_turn([msg('admin', '好')], kind='dm')[0]
    assert run_turn([msg('member', '好')], initiator='member')[0]
    assert run_turn([msg('member', '好')], initiator='admin')[0] is None


if __name__ == '__main__':
    for t in (test_wording, test_batch, test_turn):
        t()
        print(f'{t.__name__}: ok')
    print('ALL PASSED')
