# LongMemEval data

The JSON files are not in this repository. Download the cleaned release:

```bash
cd eval/data
curl -L -o longmemeval_oracle.json \
  https://huggingface.co/datasets/xiaowu0162/longmemeval-cleaned/resolve/main/longmemeval_oracle.json
```

`longmemeval_oracle.json` is about 15 MB and keeps only the evidence sessions. The S file is about 277 MB, and the M file is about 2.7 GB. Use those two when you want the full history:

```bash
curl -L -o longmemeval_s_cleaned.json \
  https://huggingface.co/datasets/xiaowu0162/longmemeval-cleaned/resolve/main/longmemeval_s_cleaned.json
curl -L -o longmemeval_m_cleaned.json \
  https://huggingface.co/datasets/xiaowu0162/longmemeval-cleaned/resolve/main/longmemeval_m_cleaned.json
```

Run from the repository root:

```bash
go test ./eval/ -run TestLongMemEvalDataset -count=1 -v
```

The test reads `eval/data/longmemeval_oracle.json` when that file exists. Point it at another file with `-longmemeval`, and cut a trial run short with `-longmemeval-limit`:

```bash
go test ./eval/ -run TestLongMemEvalDataset -count=1 -v \
  -longmemeval eval/data/longmemeval_s_cleaned.json \
  -longmemeval-limit 20
```

The score is session-level retrieval. `recall_all@5` is the share of questions whose evidence sessions all appear in the top 5 notes. Abstention questions are skipped. No model is called.

Dataset and metric: https://github.com/xiaowu0162/LongMemEval (MIT).

## Active search with distractors

Run this optional diagnostic with the public Oracle file from the repository root.

```bash
go test ./eval -count=1 -v -run '^TestActiveRecallWithDistractors$' -longmemeval eval/data/longmemeval_oracle.json
```

The official adapter includes historical notes. This diagnostic uses active search with one graph hop, samples every fourth row starting at index zero, skips abstentions and adds twelve sessions from other questions at a deterministic stride of 17. Equal note ages control for recency. Recall@5 averages the fraction of gold session IDs found per question. MRR@5 uses the first gold rank. The non-gold share is pooled across returned results. Cross-question distractors have no independent relevance judgments, so report this stress test separately from official benchmark scores.

To examine dated temporal queries separately, run this additional diagnostic.

```bash
go test ./eval -count=1 -v -run '^TestActiveRecallTemporalWithDates$' -longmemeval eval/data/longmemeval_oracle.json
```

It selects temporal reasoning questions outside the every-fourth-row sample and skips abstentions. The same deterministic distractor selection runs with original dates for all sessions. Missing dates fail the test. The two slices have disjoint question IDs but can share distractor sessions. This measures evidence retrieval. It does not grade generated answers or establish the relevance of every non-gold hit.
