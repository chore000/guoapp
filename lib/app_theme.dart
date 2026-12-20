import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

/// 红果鉴视觉体系：深墨底 + 暖白字 + 玫红强调 + 琥珀金点缀。
///
/// 参考 ShortDramaBox 的暗色影院感与胶囊化控件，但所有实现均为本项目的
/// Flutter 原生代码，不复用其前端资产。
abstract final class AppTheme {
  static const brand = Color(0xFFFF4D6D);
  static const brandDeep = Color(0xFFD7264A);
  static const gold = Color(0xFFE3C08A);
  static const goldDeep = Color(0xFF9C6F28);
  static const ink = Color(0xFF09090D);
  static const paper = Color(0xFFF6F3EC);

  static final light = _theme(Brightness.light);
  static final dark = _theme(Brightness.dark);

  static ThemeMode mode(String preference) => switch (preference) {
    'light' => ThemeMode.light,
    'dark' => ThemeMode.dark,
    _ => ThemeMode.system,
  };

  static String label(String preference) => switch (preference) {
    'light' => '浅色',
    'dark' => '深色',
    _ => '跟随系统',
  };

  static SystemUiOverlayStyle systemBars(Brightness brightness) {
    final icons = brightness == Brightness.dark
        ? Brightness.light
        : Brightness.dark;
    return SystemUiOverlayStyle(
      statusBarColor: Colors.transparent,
      statusBarIconBrightness: icons,
      statusBarBrightness: brightness,
      systemStatusBarContrastEnforced: false,
      systemNavigationBarColor: Colors.transparent,
      systemNavigationBarDividerColor: Colors.transparent,
      systemNavigationBarIconBrightness: icons,
      systemNavigationBarContrastEnforced: false,
    );
  }

  static ColorScheme _scheme(Brightness brightness) {
    final dark = brightness == Brightness.dark;
    return ColorScheme.fromSeed(
      seedColor: dark ? brand : brandDeep,
      brightness: brightness,
      primary: dark ? brand : brandDeep,
      onPrimary: dark ? const Color(0xFF2A0710) : Colors.white,
      primaryContainer: dark
          ? const Color(0xFF4A1622)
          : const Color(0xFFFFDCE3),
      onPrimaryContainer: dark
          ? const Color(0xFFFFD9DF)
          : const Color(0xFF5C0F1F),
      secondary: dark ? gold : goldDeep,
      onSecondary: dark ? const Color(0xFF2A1D06) : Colors.white,
      secondaryContainer: dark
          ? const Color(0xFF3D2E14)
          : const Color(0xFFF3E2C2),
      onSecondaryContainer: dark
          ? const Color(0xFFF3DDB6)
          : const Color(0xFF3F2B0A),
      tertiary: dark ? gold : goldDeep,
      surface: dark ? const Color(0xFF14141C) : const Color(0xFFFFFDF8),
      onSurface: dark ? const Color(0xFFF2EFE9) : const Color(0xFF191611),
      onSurfaceVariant: dark
          ? const Color(0xFFA7A199)
          : const Color(0xFF6C6457),
      outline: dark ? const Color(0xFF8A8580) : const Color(0xFF8C836F),
      outlineVariant: dark
          ? const Color(0xFF2A2A35)
          : const Color(0xFFDCD4C4),
      surfaceContainerLowest: dark
          ? const Color(0xFF0A0A0F)
          : const Color(0xFFFFFDF8),
      surfaceContainerLow: dark
          ? const Color(0xFF101017)
          : const Color(0xFFF6F1E8),
      surfaceContainer: dark
          ? const Color(0xFF181821)
          : const Color(0xFFF1EBE0),
      surfaceContainerHigh: dark
          ? const Color(0xFF20202B)
          : const Color(0xFFEBE4D6),
      surfaceContainerHighest: dark
          ? const Color(0xFF2A2A38)
          : const Color(0xFFE3DBCB),
      surfaceTint: Colors.transparent,
    );
  }

  static ThemeData _theme(Brightness brightness) {
    final dark = brightness == Brightness.dark;
    final scheme = _scheme(brightness);
    final background = dark ? ink : paper;
    final buttonShape = RoundedRectangleBorder(
      borderRadius: BorderRadius.circular(14),
    );
    final base = ThemeData(
      useMaterial3: true,
      brightness: brightness,
      colorScheme: scheme,
    ).textTheme;
    final applied = base.apply(
      bodyColor: scheme.onSurface,
      displayColor: scheme.onSurface,
    );
    final textTheme = applied.copyWith(
      headlineSmall: applied.headlineSmall?.copyWith(
        fontWeight: FontWeight.w800,
        letterSpacing: -.2,
      ),
      titleLarge: applied.titleLarge?.copyWith(
        fontWeight: FontWeight.w800,
        letterSpacing: -.1,
      ),
      titleMedium: applied.titleMedium?.copyWith(fontWeight: FontWeight.w700),
      titleSmall: applied.titleSmall?.copyWith(
        fontWeight: FontWeight.w700,
        letterSpacing: .2,
      ),
      bodyMedium: applied.bodyMedium?.copyWith(height: 1.5),
      bodySmall: applied.bodySmall?.copyWith(color: scheme.onSurfaceVariant),
      labelLarge: applied.labelLarge?.copyWith(
        fontWeight: FontWeight.w700,
        letterSpacing: .2,
      ),
    );
    return ThemeData(
      useMaterial3: true,
      brightness: brightness,
      colorScheme: scheme,
      scaffoldBackgroundColor: background,
      textTheme: textTheme,
      appBarTheme: AppBarTheme(
        backgroundColor: background,
        foregroundColor: scheme.onSurface,
        surfaceTintColor: Colors.transparent,
        scrolledUnderElevation: 0,
        elevation: 0,
        toolbarHeight: 60,
        centerTitle: false,
        titleTextStyle: TextStyle(
          color: scheme.onSurface,
          fontSize: 18,
          fontWeight: FontWeight.w800,
          letterSpacing: .2,
        ),
        systemOverlayStyle: systemBars(brightness),
      ),
      dividerTheme: DividerThemeData(
        color: scheme.outlineVariant,
        thickness: 1,
        space: 1,
      ),
      cardTheme: CardThemeData(
        color: scheme.surface,
        surfaceTintColor: Colors.transparent,
        elevation: 0,
        margin: EdgeInsets.zero,
        clipBehavior: Clip.antiAlias,
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(16),
          side: BorderSide(color: scheme.outlineVariant, width: .6),
        ),
      ),
      filledButtonTheme: FilledButtonThemeData(
        style: FilledButton.styleFrom(
          backgroundColor: scheme.primary,
          foregroundColor: scheme.onPrimary,
          disabledBackgroundColor: scheme.surfaceContainerHigh,
          disabledForegroundColor: scheme.onSurfaceVariant,
          minimumSize: const Size(0, 44),
          padding: const EdgeInsets.symmetric(horizontal: 18, vertical: 12),
          shape: buttonShape,
          elevation: 0,
          textStyle: const TextStyle(
            fontSize: 14,
            fontWeight: FontWeight.w700,
            letterSpacing: .2,
          ),
        ),
      ),
      outlinedButtonTheme: OutlinedButtonThemeData(
        style: OutlinedButton.styleFrom(
          foregroundColor: scheme.onSurface,
          minimumSize: const Size(0, 44),
          padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 12),
          side: BorderSide(color: scheme.outlineVariant),
          shape: buttonShape,
          textStyle: const TextStyle(
            fontSize: 14,
            fontWeight: FontWeight.w600,
          ),
        ),
      ),
      textButtonTheme: TextButtonThemeData(
        style: TextButton.styleFrom(
          foregroundColor: scheme.primary,
          shape: buttonShape,
          textStyle: const TextStyle(
            fontSize: 14,
            fontWeight: FontWeight.w600,
          ),
        ),
      ),
      chipTheme: ChipThemeData(
        backgroundColor: scheme.surfaceContainerHigh,
        selectedColor: scheme.primary,
        disabledColor: scheme.surfaceContainerLow,
        secondarySelectedColor: scheme.primary,
        labelStyle: TextStyle(
          color: scheme.onSurfaceVariant,
          fontSize: 12.5,
          fontWeight: FontWeight.w600,
        ),
        secondaryLabelStyle: TextStyle(
          color: scheme.onPrimary,
          fontSize: 12.5,
          fontWeight: FontWeight.w700,
        ),
        side: BorderSide.none,
        shape: const StadiumBorder(),
        padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 6),
        showCheckmark: false,
        elevation: 0,
        pressElevation: 0,
      ),
      inputDecorationTheme: InputDecorationTheme(
        filled: true,
        fillColor: scheme.surfaceContainer,
        hintStyle: TextStyle(color: scheme.onSurfaceVariant),
        contentPadding: const EdgeInsets.symmetric(
          horizontal: 14,
          vertical: 12,
        ),
        border: OutlineInputBorder(
          borderRadius: BorderRadius.circular(14),
          borderSide: BorderSide.none,
        ),
        enabledBorder: OutlineInputBorder(
          borderRadius: BorderRadius.circular(14),
          borderSide: BorderSide(color: scheme.outlineVariant, width: .6),
        ),
        focusedBorder: OutlineInputBorder(
          borderRadius: BorderRadius.circular(14),
          borderSide: BorderSide(color: scheme.primary, width: 1.4),
        ),
      ),
      dialogTheme: DialogThemeData(
        backgroundColor: scheme.surface,
        surfaceTintColor: Colors.transparent,
        elevation: 12,
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(22),
          side: BorderSide(color: scheme.outlineVariant, width: .7),
        ),
        titleTextStyle: TextStyle(
          color: scheme.onSurface,
          fontSize: 17,
          fontWeight: FontWeight.w800,
        ),
        contentTextStyle: TextStyle(
          color: scheme.onSurfaceVariant,
          fontSize: 14,
          height: 1.55,
        ),
      ),
      bottomSheetTheme: BottomSheetThemeData(
        backgroundColor: scheme.surface,
        modalBackgroundColor: scheme.surface,
        surfaceTintColor: Colors.transparent,
        elevation: 8,
        showDragHandle: true,
        dragHandleColor: scheme.outline,
        shape: const RoundedRectangleBorder(
          borderRadius: BorderRadius.vertical(top: Radius.circular(24)),
        ),
      ),
      snackBarTheme: SnackBarThemeData(
        behavior: SnackBarBehavior.floating,
        backgroundColor: dark
            ? const Color(0xFF2A2A36)
            : const Color(0xFF1F1D1A),
        contentTextStyle: const TextStyle(
          color: Color(0xFFF4F1EB),
          fontSize: 13.5,
        ),
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(12),
        ),
        elevation: 4,
      ),
      popupMenuTheme: PopupMenuThemeData(
        color: scheme.surfaceContainerHigh,
        surfaceTintColor: Colors.transparent,
        elevation: 10,
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(14),
          side: BorderSide(color: scheme.outlineVariant, width: .6),
        ),
        textStyle: TextStyle(color: scheme.onSurface, fontSize: 13.5),
      ),
      tooltipTheme: TooltipThemeData(
        waitDuration: const Duration(milliseconds: 350),
        decoration: BoxDecoration(
          color: dark ? const Color(0xFFF2EFE9) : const Color(0xFF1F1D1A),
          borderRadius: BorderRadius.circular(8),
        ),
        textStyle: TextStyle(
          color: dark ? const Color(0xFF17161A) : const Color(0xFFF4F1EB),
          fontSize: 12,
        ),
        padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 5),
      ),
      listTileTheme: ListTileThemeData(
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(14),
        ),
        contentPadding: const EdgeInsets.symmetric(horizontal: 14),
        minVerticalPadding: 8,
      ),
      scrollbarTheme: ScrollbarThemeData(
        thickness: const WidgetStatePropertyAll(7),
        radius: const Radius.circular(99),
        thumbColor: WidgetStatePropertyAll(
          scheme.onSurfaceVariant.withValues(alpha: .32),
        ),
        crossAxisMargin: 2,
      ),
      progressIndicatorTheme: ProgressIndicatorThemeData(
        color: scheme.primary,
        linearTrackColor: scheme.surfaceContainerHigh,
        circularTrackColor: Colors.transparent,
      ),
      sliderTheme: SliderThemeData(
        activeTrackColor: scheme.primary,
        thumbColor: scheme.primary,
        inactiveTrackColor: scheme.surfaceContainerHighest,
        overlayColor: scheme.primary.withValues(alpha: .12),
        trackHeight: 3,
      ),
      navigationBarTheme: NavigationBarThemeData(
        backgroundColor: background,
        surfaceTintColor: Colors.transparent,
        elevation: 0,
        indicatorColor: scheme.primary.withValues(alpha: .16),
        labelTextStyle: WidgetStateProperty.resolveWith(
          (states) => TextStyle(
            fontSize: 11.5,
            fontWeight: states.contains(WidgetState.selected)
                ? FontWeight.w700
                : FontWeight.w500,
            color: states.contains(WidgetState.selected)
                ? scheme.primary
                : scheme.onSurfaceVariant,
          ),
        ),
        iconTheme: WidgetStateProperty.resolveWith(
          (states) => IconThemeData(
            color: states.contains(WidgetState.selected)
                ? scheme.primary
                : scheme.onSurfaceVariant,
          ),
        ),
      ),
      navigationRailTheme: NavigationRailThemeData(
        backgroundColor: dark
            ? const Color(0xFF0C0C12)
            : const Color(0xFFF1ECE2),
        useIndicator: true,
        indicatorColor: scheme.primary.withValues(alpha: dark ? .18 : .10),
        indicatorShape: const StadiumBorder(),
        selectedIconTheme: IconThemeData(color: scheme.primary, size: 22),
        unselectedIconTheme: IconThemeData(
          color: scheme.onSurfaceVariant,
          size: 21,
        ),
        selectedLabelTextStyle: TextStyle(
          color: scheme.primary,
          fontWeight: FontWeight.w700,
          fontSize: 13.5,
        ),
        unselectedLabelTextStyle: TextStyle(
          color: scheme.onSurfaceVariant,
          fontWeight: FontWeight.w500,
          fontSize: 13.5,
        ),
      ),
    );
  }
}
