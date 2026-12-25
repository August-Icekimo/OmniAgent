"""ModelRouter 的路由與 fallback：用假 client 與固定設定，不連網、不需 API key。

需要 brain 的相依套件，由 omni-agent/scripts/test.sh 在 brain image 裡跑。
"""
import asyncio
import os
import sys

sys.path.insert(0, os.path.abspath('omni-agent/brain'))

from agent import graph
from llm import Message, ModelRouter, Role
from llm.base import LLMResponse

CONFIG = {
    'providers': {
        'a': {'model': 'a-1', 'max_tokens': 1000, 'supports_temperature': False},
        'b': {'model': 'b-1'},
        'gemini': {'model': 'g-1'},
    },
    'routing_rules': [
        {'name': 'low', 'condition': "message_type == 'image'", 'provider': 'a', 'priority': 1},
        {'name': 'high', 'condition': "message_type == 'image'", 'provider': 'b', 'priority': 9},
        {'name': 'missing', 'condition': "message_type in ('sticker', 'animation')", 'provider': 'nope', 'priority': 5},
    ],
    'fallback_chain': ['a', 'b', 'gemini'],
}


class Fake:
    def __init__(self, name, fail=None, vision=True, reply='hi'):
        self.name, self.fail, self.vision, self.reply, self.calls = name, fail, vision, reply, []

    def provider_name(self): return self.name
    def model_name(self): return self.name + '-1'
    async def supports_vision(self): return self.vision

    async def chat(self, messages, **kw):
        self.calls.append(kw)
        if self.fail:
            raise self.fail(self.name)
        return LLMResponse(content=self.reply, model=kw['model'], provider=self.name)


def make(**opts):
    r = ModelRouter()
    r._config, r._default_provider = CONFIG, 'a'
    for n in ('a', 'b', 'gemini'):
        r.register(Fake(n, **opts.get(n, {})))
    return r


def called(r):
    return [n for n, c in r._clients.items() if c.calls]


def chat(r, content='q', **kw):
    return asyncio.run(r.chat([Message(role=Role.USER, content=content)], **kw))


DOWN = {'fail': ConnectionError}
IMAGE, VIDEO = [{'type': 'image'}], [{'type': 'video'}]


def test_select():
    r = make()
    assert r.select_provider({'message_type': 'image'})['provider'] == 'b'  # 優先級高的先
    assert r.select_provider({'message_type': 'sticker'})['provider'] == 'a'  # 規則指到未註冊的 → 預設
    assert r.select_provider({'message_type': 'text', 'text': 'x'})['provider'] == 'a'
    for t in ('voice', 'video'):
        assert r.select_provider({'message_type': t})['provider'] == 'gemini'


def test_fallback():
    r = make()
    res = chat(r)
    assert (res.provider, res.content, called(r)) == ('a', 'hi', ['a'])

    r = make(a=DOWN)
    res = chat(r)
    assert (res.provider, res.content, called(r)) == ('b', '🤔 hi', ['a', 'b'])

    r = make(b=DOWN)  # 指定的先試，再從鏈頭開始
    assert chat(r, provider='b').provider == 'a' and called(r) == ['a', 'b']

    # client 內部的 TypeError 就是失敗，不能對同一個 provider 再呼叫一次
    r = make(a={'fail': TypeError})
    assert chat(r).provider == 'b' and len(r._clients['a'].calls) == 1

    # 備援回空白：保持空字串，呼叫端才判斷得出來
    assert chat(make(a=DOWN, b={'reply': ''})).content == ''

    try:
        chat(make(a=DOWN, b=DOWN, gemini=DOWN))
    except RuntimeError:
        pass
    else:
        raise AssertionError('text: all providers failing must raise')


def test_multimodal():
    r = make(a={'vision': False})  # 能力不符而略過不算 fallback，不加 🤔
    res = chat(r, IMAGE)
    assert (res.provider, res.content, called(r)) == ('b', 'hi', ['b'])
    r = make()
    assert chat(r, VIDEO).provider == 'gemini' and called(r) == ['gemini']
    # 多模態全敗：不 raise，回空字串，呼叫端要當失敗處理
    res = chat(make(gemini=DOWN), VIDEO)
    assert (res.content, res.provider) == ('', 'none')


def test_params():
    def sent(target, **kw):
        r = make()
        chat(r, provider=target, **kw)
        return r._clients[target].calls[0]
    a = sent('a', temperature=0.3)
    assert a['model'] == 'a-1' and a['temperature'] is None and a['max_tokens'] == 1000
    assert sent('a', max_tokens=50)['max_tokens'] == 50
    assert sent('a', max_tokens=5000)['max_tokens'] == 1000  # 設定值是上限
    b = sent('b', temperature=0.3)
    assert b['temperature'] == 0.3 and b['max_tokens'] == 4096


def test_nodes_sync_provider():
    """fallback 換手後 selected_provider 要跟著換，否則回覆底部的模型名稱會標錯。"""
    for node in (graph.agent_node, graph.reporter_node):
        out = asyncio.run(node({
            'messages': [Message(role=Role.USER, content='q')], 'system_prompt': '', 'user_role': 'member',
            'model_router': make(a=DOWN), 'selected_provider': 'a', 'skill_result': {'analysis': 'x'}}))
        assert out['selected_provider'] == 'b', (node.__name__, out.get('selected_provider'))


if __name__ == '__main__':
    for t in (test_select, test_fallback, test_multimodal, test_params, test_nodes_sync_provider):
        t()
        print(f'{t.__name__}: ok')
    print('ALL PASSED')
