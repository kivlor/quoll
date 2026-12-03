| run | score | model | flags |
|---|---|---|---|
| [baseline 20261201-091753](20261201-091753-baseline.json) | 1/6 | 217002fa8008ef4f | default |
| [tool-fixes 20261201-102218](20261201-102218-tool-fixes.json) | 6/6 | 217002fa8008ef4f | default |
| [qwen2b-q4km 20261202-042448](20261202-042448-qwen2b-q4km.json) | 4/6 | aaf42c8b7c3cab2b | -model /home/kivlor/.quoll/models/Qwen3.5-2B-Q4_K_M.gguf |
| [qwen2b-q4km-nothink 20261202-042542](20261202-042542-qwen2b-q4km-nothink.json) | 4/6 | aaf42c8b7c3cab2b | -thinking=false -model /home/kivlor/.quoll/models/Qwen3.5-2B-Q4_K_M.gguf |
| [qwen2b-q4km-t8k 20261202-042754](20261202-042754-qwen2b-q4km-t8k.json) | 4/6 | aaf42c8b7c3cab2b | -max-tokens 8192 -model /home/kivlor/.quoll/models/Qwen3.5-2B-Q4_K_M.gguf |
| [qwen2b-q4km-t8k-fixed 20261202-043315](20261202-043315-qwen2b-q4km-t8k-fixed.json) | 3/6 | aaf42c8b7c3cab2b | -max-tokens 8192 -model /home/kivlor/.quoll/models/Qwen3.5-2B-Q4_K_M.gguf |
| [qwen2b-q4km-nothink-t8k 20261202-043435](20261202-043435-qwen2b-q4km-nothink-t8k.json) | 5/6 | aaf42c8b7c3cab2b | -thinking=false -max-tokens 8192 -model /home/kivlor/.quoll/models/Qwen3.5-2B-Q4_K_M.gguf |
| [qwen08b-q4km-nothink-t8k 20261202-044123](20261202-044123-qwen08b-q4km-nothink-t8k.json) | 2/6 | bd258782e35f7f45 | -thinking=false -max-tokens 8192 -model /home/kivlor/.quoll/models/Qwen3.5-0.8B-Q4_K_M.gguf |
| [suite18-4b-default 20261202-054712](20261202-054712-suite18-4b-default.json) | 13/18 | 217002fa8008ef4f | default |
| [suite18-2b-nothink-t8k 20261202-055044](20261202-055044-suite18-2b-nothink-t8k.json) | 11/18 | aaf42c8b7c3cab2b | -thinking=false -max-tokens 8192 -model /home/kivlor/.quoll/models/Qwen3.5-2B-Q4_K_M.gguf |
| [suite18-4b-nothink-t8k 20261202-055432](20261202-055432-suite18-4b-nothink-t8k.json) | 15/18 | 217002fa8008ef4f | -thinking=false -max-tokens 8192 |
| [suite18-27b-nothink-t8k 20261202-063632](20261202-063632-suite18-27b-nothink-t8k.json) | 16/18 | 84b5f7f112156d63 | -thinking=false -max-tokens 8192 -model /root/models/Qwen3.5-27B-Q4_K_M.gguf |
| [quoll2b-tuned 20261203-015425](20261203-015425-quoll2b-tuned.json) | 17/18 | 217002fa8008ef4f | 8192 |
| [quoll2b-tuned-defaults 20261203-015510](20261203-015510-quoll2b-tuned-defaults.json) | 3/3 | 217002fa8008ef4f | default |
| [quoll2b-tuned-default-flags 20261203-015626](20261203-015626-quoll2b-tuned-default-flags.json) | 13/18 | 217002fa8008ef4f | default |
| [quoll2b-tuned-defaults-v2 20261203-015750](20261203-015750-quoll2b-tuned-defaults-v2.json) | 14/18 | 217002fa8008ef4f | default |
| [quoll2b-tuned-retry4 20261203-015857](20261203-015857-quoll2b-tuned-retry4.json) | 1/4 | 217002fa8008ef4f | 8192 |
