import 'package:flutter/material.dart';

import 'remote_download.dart';

/// 「下载到电脑」：手机只下发任务，剧集存在电脑上。
class RemoteDownloadScreen extends StatefulWidget {
  const RemoteDownloadScreen({super.key});

  @override
  State<RemoteDownloadScreen> createState() => _RemoteDownloadScreenState();
}

class _RemoteDownloadScreenState extends State<RemoteDownloadScreen> {
  final _address = TextEditingController();
  final _token = TextEditingController();
  bool _enabled = false;
  bool _loading = true;
  bool _testing = false;
  String _message = '';
  bool _messageIsError = false;

  @override
  void initState() {
    super.initState();
    _load();
  }

  @override
  void dispose() {
    _address.dispose();
    _token.dispose();
    super.dispose();
  }

  Future<void> _load() async {
    final settings = await RemoteDownloadSettings.load();
    if (!mounted) return;
    setState(() {
      _enabled = settings.enabled;
      _address.text = settings.base;
      _token.text = settings.token;
      _loading = false;
    });
  }

  Future<void> _save() async {
    await RemoteDownloadSettings.save(
      enabled: _enabled,
      base: _address.text,
      token: _token.text,
    );
    if (!mounted) return;
    setState(() {
      _message = _enabled ? '已开启：以后下载都交给电脑' : '已关闭：下载回到手机本机';
      _messageIsError = false;
    });
  }

  Future<void> _test() async {
    setState(() {
      _testing = true;
      _message = '正在连接…';
      _messageIsError = false;
    });
    await RemoteDownloadSettings.save(
      base: _address.text,
      token: _token.text,
    );
    try {
      await RemoteDownloadClient.ping();
      final jobs = await RemoteDownloadClient.jobs();
      if (!mounted) return;
      setState(() {
        _message = '连接成功，电脑端当前 ${jobs.length} 个下载任务';
        _messageIsError = false;
      });
    } catch (error) {
      if (!mounted) return;
      setState(() {
        _message = error.toString();
        _messageIsError = true;
      });
    } finally {
      if (mounted) setState(() => _testing = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return Scaffold(
      appBar: AppBar(title: const Text('下载到电脑')),
      body: _loading
          ? const Center(child: CircularProgressIndicator())
          : ListView(
              padding: const EdgeInsets.fromLTRB(16, 12, 16, 24),
              children: [
                Card(
                  clipBehavior: Clip.antiAlias,
                  child: SwitchListTile(
                    key: const ValueKey('remote-download-toggle'),
                    value: _enabled,
                    onChanged: (value) async {
                      setState(() => _enabled = value);
                      await _save();
                    },
                    title: const Text('下载交给电脑'),
                    subtitle: const Text('开启后手机只下发任务，不在本机保存剧集'),
                  ),
                ),
                const SizedBox(height: 16),
                Text('电脑端地址', style: theme.textTheme.titleSmall),
                const SizedBox(height: 8),
                TextField(
                  key: const ValueKey('remote-download-address'),
                  controller: _address,
                  keyboardType: TextInputType.url,
                  decoration: const InputDecoration(
                    hintText: '192.168.1.5:8977',
                    helperText: '在电脑上打开「设置 → 局域网网页版 → 应用并启动」',
                  ),
                ),
                const SizedBox(height: 16),
                Text('访问口令', style: theme.textTheme.titleSmall),
                const SizedBox(height: 8),
                TextField(
                  key: const ValueKey('remote-download-token'),
                  controller: _token,
                  obscureText: false,
                  decoration: const InputDecoration(
                    hintText: '电脑上没设口令就留空',
                  ),
                ),
                const SizedBox(height: 20),
                Row(
                  children: [
                    Expanded(
                      child: FilledButton.tonal(
                        key: const ValueKey('remote-download-test'),
                        onPressed: _testing ? null : _test,
                        child: Text(_testing ? '连接中…' : '测试连接'),
                      ),
                    ),
                    const SizedBox(width: 12),
                    Expanded(
                      child: FilledButton(
                        onPressed: _testing ? null : _save,
                        child: const Text('保存'),
                      ),
                    ),
                  ],
                ),
                if (_message.isNotEmpty) ...[
                  const SizedBox(height: 16),
                  Text(
                    _message,
                    style: theme.textTheme.bodySmall?.copyWith(
                      color: _messageIsError
                          ? theme.colorScheme.error
                          : theme.colorScheme.primary,
                    ),
                  ),
                ],
                const SizedBox(height: 24),
                Card(
                  child: Padding(
                    padding: const EdgeInsets.all(14),
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Text('这样安排之后', style: theme.textTheme.titleSmall),
                        const SizedBox(height: 8),
                        Text(
                          '· 手机上点「下载」，任务会发给电脑执行，手机不占空间\n'
                          '· 剧集只有电脑上一份，统一管理和备份\n'
                          '· 手机想看时直接在线播放，不在本机保存\n'
                          '· 两台设备要在同一个 Wi-Fi 下',
                          style: theme.textTheme.bodySmall,
                        ),
                      ],
                    ),
                  ),
                ),
              ],
            ),
    );
  }
}
