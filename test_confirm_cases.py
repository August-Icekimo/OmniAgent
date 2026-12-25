"""確認詞規則：brain 與 gateway 跑同一份案例（omni-agent/testdata/confirm_cases.json），兩邊不能各改各的。

    python test_confirm_cases.py

Go 端：cd omni-agent/gateway && go test ./internal/handler/
案例欄位：brain＝affirm／cancel／none；question＝是否算反問；gateway＝沒點名時 isConfirmReply 的結果
（gateway 只處理沒點名的訊息，所以叫了 Cindy 的案例 gateway 為 false、brain 仍要認得）。
"""
import json
import os
import sys

ROOT = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(ROOT, 'omni-agent/brain'))

from agent import confirm


def main():
    with open(os.path.join(ROOT, 'omni-agent/testdata/confirm_cases.json'), encoding='utf-8') as f:
        cases = json.load(f)
    for c in cases:
        t = c['text']
        got = 'affirm' if confirm.is_affirmative(t) else 'cancel' if confirm.is_cancel(t) else 'none'
        assert got == c['brain'], f"{t!r}: brain={got}, want {c['brain']}"
        assert confirm.is_confirm_question(t) == c['question'], f'{t!r}: question'
        # 沒提到 Cindy 時，兩邊的結論必須相同
        if 'cindy' not in t.lower():
            assert c['gateway'] == (c['brain'] != 'none'), f'{t!r}: gateway / brain disagree'
    # 新增確認詞或問號時，案例檔也要補，gateway 那邊沒跟上才會被測出來
    texts = {c['text'] for c in cases}
    missing = (confirm._AFFIRMATIVE | confirm._CANCEL) - texts
    missing |= set(confirm._QUESTION_MARKS) - set(''.join(texts))
    assert not missing, f'missing from confirm_cases.json: {missing}'
    print(f'{len(cases)} cases ok')


if __name__ == '__main__':
    main()
    print('ALL PASSED')
