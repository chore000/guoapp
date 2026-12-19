import 'dart:convert';
import 'dart:io';
import 'dart:ui';

import 'package:flutter/foundation.dart';

import 'app_build.dart';

/// Flutter/Dart 侧异常落盘。
///
/// 未捕获的异步错误默认会终止 isolate，表现为窗口直接消失、不留现场。
/// 这里同时接管 zone、Flutter framework 与 engine 三个错误入口：
/// 既避免静默退出，也把堆栈写到本地日志便于事后定位。
class AppDiagnostics {
  AppDiagnostics._();

  static const int _maxBytes = 2 * 1024 * 1024;
  static bool _installed = false;
  static File? _file;
  static final DateTime _started = DateTime.now();

  static void install() {
    if (_installed) return;
    _installed = true;
    _resolveFile();

    FlutterError.onError = (FlutterErrorDetails details) {
      FlutterError.presentError(details);
      _write(
        level: 'flutter',
        message: details.exceptionAsString(),
        stack: details.stack,
        context: details.context?.toString(),
      );
    };

    PlatformDispatcher.instance.onError = (Object error, StackTrace stack) {
      _write(level: 'engine', message: error.toString(), stack: stack);
      // 返回 true 表示已处理，阻止默认行为终止 isolate。
      return true;
    };

    track('app.start', 'app=$appName');
  }

  /// 轻量行为追踪，用于还原退出前最后一步。
  static void track(String event, [String detail = '']) {
    _write(level: 'track', message: detail.isEmpty ? event : '$event $detail');
  }

  /// zone 捕获到的未处理异步异常。
  static void report(
    Object error,
    StackTrace stack, {
    String source = 'async',
  }) {
    _write(level: source, message: error.toString(), stack: stack);
  }

  static void _resolveFile() {
    try {
      String? base;
      if (Platform.isWindows) {
        base = Platform.environment['APPDATA'];
      } else if (Platform.isMacOS) {
        final home = Platform.environment['HOME'];
        if (home == null) return;
        base = '$home/Library/Application Support';
      } else {
        // 移动端走应用私有目录，避免异步 path_provider 依赖。
        return;
      }
      if (base == null || base.isEmpty) return;
      final directory = Directory(
        '$base${Platform.pathSeparator}$appName'
        '${Platform.pathSeparator}$appName${Platform.pathSeparator}logs',
      );
      if (!directory.existsSync()) {
        directory.createSync(recursive: true);
      }
      _file = File('${directory.path}${Platform.pathSeparator}flutter.log');
    } catch (_) {
      // 诊断初始化失败不能影响启动。
    }
  }

  static void _write({
    required String level,
    required String message,
    StackTrace? stack,
    String? context,
  }) {
    final file = _file;
    if (file == null) return;
    try {
      final now = DateTime.now();
      final trimmed = message.length > 4000
          ? message.substring(0, 4000)
          : message;
      final entry = <String, Object?>{
        'time': now.toIso8601String(),
        'uptimeMs': now.difference(_started).inMilliseconds,
        'level': level,
        'message': trimmed,
        if (context != null && context.isNotEmpty) 'context': context,
        if (stack != null) 'stack': stack.toString(),
      };
      final data = '${jsonEncode(entry)}\n';
      if (file.existsSync() && file.lengthSync() + data.length > _maxBytes) {
        final rotated = File('${file.path}.1');
        if (rotated.existsSync()) rotated.deleteSync();
        file.renameSync(rotated.path);
      }
      file.writeAsStringSync(data, mode: FileMode.append, flush: true);
    } catch (_) {
      // 诊断落盘失败不能影响应用运行。
    }
  }
}
