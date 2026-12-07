import 'dart:math';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import 'core_bridge.dart';
import 'local_store.dart';

/// 局域网网页版：把本机的站源与播放能力通过 HTTP 暴露给同一网络下的手机、平板与电视。
class WebServerScreen extends StatefulWidget {
  const WebServerScreen({
    super.key,
    required this.repository,
    required this.store,
  });
  final AppRepository repository;
  final LocalStore store;

  @override
  State<WebServerScreen> createState() => _WebServerScreenState();
}

class _WebServerScreenState extends State<WebServerScreen> {
  final _port = TextEditingController();
  final _token = TextEditingController();
  bool _busy = false;
  String? _message;
  List<String> _addresses = const [];
  bool _running = false;

  @override
  void initState() {
    super.initState();
    _port.text = widget.store.webServerPort.toString();
    _token.text = widget.store.webServerToken;
    _refresh();
  }

  @override
  void dispose() {
    _port.dispose();
    _token.dispose();
    super.dispose();
  }

  AppRepository get repository => widget.repository;
  LocalStore get store => widget.store;

  Future<void> _refresh() async {
    try {
      final data = await repository.webServer('status', const {});
      if (!mounted) return;
      setState(() {
        _running = data['running'] == true;
        _addresses = (data['addresses'] as List? ?? const [])
            .whereType<String>()
            .toList();
        final port = data['port'];
        if (port is int && port > 0) _port.text = port.toString();
      });
    } catch (error) {
      if (mounted) setState(() => _message = error.toString());
    }
  }

  Future<void> _run(Future<void> Function() work) async {
    if (_busy) return;
    setState(() {
      _busy = true;
      _message = null;
    });
    try {
      await work();
      await _refresh();
    } catch (error) {
      if (mounted) setState(() => _message = error.toString());
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  int get _portValue {
    final value = int.tryParse(_port.text.trim());
    return value == null || value < 1024 || value > 65535 ? 8977 : value;
  }

  Future<void> _start() => _run(() async {
    final port = _portValue;
    final token = _token.text.trim();
    await repository.webServer('start', {'port': port, 'token': token});
    await store.setWebServer(enabled: true, port: port, token: token);
  });

  Future<void> _stop() => _run(() async {
    await repository.webServer('stop', const {});
    await store.setWebServer(
      enabled: false,
      port: _portValue,
      token: _token.text.trim(),
    );
    if (mounted) setState(() => _addresses = const []);
  });

  void _randomToken() {
    final random = Random.secure();
    const alphabet = 'abcdefghjkmnpqrstuvwxyz23456789';
    final value = List.generate(
      8,
      (_) => alphabet[random.nextInt(alphabet.length)],
    ).join();
    setState(() => _token.text = value);
  }

  Future<void> _copy(String text) async {
    await Clipboard.setData(ClipboardData(text: text));
    if (!mounted) return;
    ScaffoldMessenger.of(
      context,
    ).showSnackBar(SnackBar(content: Text('已复制：$text')));
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return Scaffold(
      appBar: AppBar(title: const Text('局域网网页版')),
      body: ListView(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 32),
        children: [
          SwitchListTile.adaptive(
            contentPadding: EdgeInsets.zero,
            title: const Text('开启网页访问'),
            subtitle: const Text('同一 Wi-Fi 下的设备用浏览器即可浏览与播放'),
            value: _running,
            onChanged: _busy
                ? null
                : (value) => value ? _start() : _stop(),
          ),
          const SizedBox(height: 8),
          TextField(
            controller: _port,
            keyboardType: TextInputType.number,
            enabled: !_busy,
            decoration: const InputDecoration(
              labelText: '访问端口',
              helperText: '1024 - 65535，默认 8977',
              border: OutlineInputBorder(),
            ),
            onSubmitted: (_) => _running ? _start() : null,
          ),
          const SizedBox(height: 14),
          TextField(
            controller: _token,
            enabled: !_busy,
            obscureText: false,
            decoration: InputDecoration(
              labelText: '访问口令',
              helperText: '留空表示同一网络下可直接打开',
              border: const OutlineInputBorder(),
              suffixIcon: IconButton(
                icon: const Icon(Icons.shuffle_rounded),
                tooltip: '随机生成',
                onPressed: _busy ? null : _randomToken,
              ),
            ),
            onSubmitted: (_) => _running ? _start() : null,
          ),
          const SizedBox(height: 14),
          FilledButton.icon(
            onPressed: _busy ? null : _start,
            icon: const Icon(Icons.play_arrow_rounded),
            label: const Text('应用并启动'),
          ),
          if (_message case final message?)
            Padding(
              padding: const EdgeInsets.only(top: 12),
              child: Text(
                message,
                style: theme.textTheme.bodyMedium?.copyWith(
                  color: theme.colorScheme.error,
                ),
              ),
            ),
          const SizedBox(height: 22),
          Text('访问地址', style: theme.textTheme.titleMedium),
          const SizedBox(height: 8),
          if (!_running)
            const Padding(
              padding: EdgeInsets.symmetric(vertical: 8),
              child: Text('服务未启动'),
            )
          else if (_addresses.isEmpty)
            const Padding(
              padding: EdgeInsets.symmetric(vertical: 8),
              child: Text('未检测到局域网地址，请确认已连接到 Wi-Fi'),
            )
          else
            for (final address in _addresses)
              Card(
                margin: const EdgeInsets.only(bottom: 8),
                child: ListTile(
                  leading: const Icon(Icons.language_rounded),
                  title: Text(address),
                  subtitle: const Text('在另一台设备的浏览器中打开'),
                  trailing: IconButton(
                    icon: const Icon(Icons.copy_rounded),
                    onPressed: () => _copy(address),
                  ),
                ),
              ),
          const SizedBox(height: 16),
          Text(
            '网页版由本机转发站源数据：播放时本机先缓存该集，再供浏览器播放；'
            '红果在网页版走公开的明文线路（360p），更高清晰度请使用电脑客户端。'
            '请不要关闭本机应用，也避免把该端口暴露到公网。',
            style: theme.textTheme.bodySmall?.copyWith(
              color: theme.colorScheme.onSurfaceVariant,
            ),
          ),
        ],
      ),
    );
  }
}
