using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Windows.Foundation;

namespace Flock.Tray.Controls;

/// <summary>
/// Lays its children out side by side and continues on the next line when they don't fit the width
/// it is given. WinUI has no such panel, and a row of buttons must keep its whole labels in every
/// language: a longer translation wraps instead of being clipped by the pane.
/// </summary>
public sealed class WrapPanel : Panel
{
    public static readonly DependencyProperty SpacingProperty = DependencyProperty.Register(
        nameof(Spacing), typeof(double), typeof(WrapPanel), new PropertyMetadata(8d, OnSpacingChanged));

    /// <summary>The lines the measure found, so the arrange lays out the same ones.</summary>
    private List<List<UIElement>>? measured;

    /// <summary>The width the measure had, to lay the same lines out unless the arrange changed it.</summary>
    private double measuredWidth;

    /// <summary>The room between two children, and between two lines.</summary>
    public double Spacing
    {
        get => (double)GetValue(SpacingProperty);
        set => SetValue(SpacingProperty, value);
    }

    private static void OnSpacingChanged(DependencyObject sender, DependencyPropertyChangedEventArgs args)
    {
        ((WrapPanel)sender).InvalidateMeasure();
    }

    protected override Size MeasureOverride(Size availableSize)
    {
        var width = availableSize.Width;
        foreach (var child in Children)
        {
            // A child wider than its line gets that whole line; the next one starts below it.
            child.Measure(new Size(width, availableSize.Height));
        }
        measuredWidth = width;
        measured = Lines(width);
        if (measured.Count == 0)
        {
            return new Size(0, 0);
        }

        var widest = measured.Max(LineWidth);
        var height = measured.Sum(LineHeight) + Spacing * (measured.Count - 1);
        return new Size(Math.Min(widest, width), height);
    }

    protected override Size ArrangeOverride(Size finalSize)
    {
        var lines = measured is not null && measuredWidth == finalSize.Width ? measured : Lines(finalSize.Width);
        double y = 0;
        foreach (var (line, height) in lines.Select(line => (line, LineHeight(line))))
        {
            double x = 0;
            foreach (var child in line)
            {
                // The line's height, so a child centers itself against a taller neighbour.
                child.Arrange(new Rect(x, y, child.DesiredSize.Width, height));
                x += child.DesiredSize.Width + Spacing;
            }
            y += height + Spacing;
        }
        return new Size(finalSize.Width, Math.Max(0, y - Spacing));
    }

    /// <summary>The children line by line: those that fit the width side by side.</summary>
    private List<List<UIElement>> Lines(double width)
    {
        List<List<UIElement>> lines = [];
        List<UIElement>? line = null;
        double nextChildOffset = 0;
        foreach (var child in Children.Where(child => child.Visibility == Visibility.Visible))
        {
            var childWidth = child.DesiredSize.Width;
            if (line is null || nextChildOffset + childWidth > width)
            {
                line = [];
                lines.Add(line);
                nextChildOffset = 0;
            }
            line.Add(child);
            nextChildOffset += childWidth + Spacing;
        }
        return lines;
    }

    private double LineWidth(List<UIElement> line) =>
        line.Sum(child => child.DesiredSize.Width) + (Spacing * Math.Max(0, line.Count - 1));

    private static double LineHeight(List<UIElement> line) =>
        line.Max(child => child.DesiredSize.Height);
}
